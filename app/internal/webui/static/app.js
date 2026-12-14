/* doge 控制台共享 UI 内核 — vanilla JS SPA，无构建步骤。web 与 desktop 复用
   同一份 UI，传输差异（api / 事件流 / confirm / prompt / 能力开关）收敛在
   /platform.js：web 服务 app/internal/webui/static/platform-web.js，desktop 服务
   其 overlay 的 platform-desktop.js（同一 interface）。 */
import { answerPermission, api, caps, confirmDialog, connect } from "/platform.js";
import { attachMenu, closeSelects, createSelect } from "/widgets.js";

window.__booted = true; // 桌面端启动诊断标记（platform-desktop.js 3s 兜底检查用）

const $ = (sel) => document.querySelector(sel);

// 模型表单的 API 格式下拉：静态占位换成自绘组件，#mf-api 保留供读写
const mfApi = createSelect({
  options: [
    ["openai-completions", "Chat Completions (/chat/completions)"],
    ["openai-responses", "OpenAI Responses (/responses)"],
    ["anthropic-messages", "Anthropic Messages (/messages)"],
  ],
  value: "openai-completions",
  searchable: false,
});
mfApi.id = "mf-api";
$("#mf-api").replaceWith(mfApi);

// Per-window identity: this tab follows its own session. sessionStorage is
// per-tab and survives reloads, so a refresh keeps the same id (and the same
// per-window session view on the server).
const clientId = (() => {
  let id = sessionStorage.getItem("doge-client");
  if (!id) {
    id =
      (crypto.randomUUID && crypto.randomUUID()) ||
      "w" + Math.random().toString(36).slice(2) + Date.now().toString(36);
    sessionStorage.setItem("doge-client", id);
  }
  return id;
})();

const state = {
  connected: false,
  busy: false,
  messages: [],       // committed transcript (from /api/session + message_end)
  streaming: null,    // partial assistant message
  streamingEl: null,
  toolChips: new Map(),
  permAsk: null,
  question: null,
  readOnly: false,
  retry: 0,
  sessionId: "",
  cwd: "",
  globalCwd: "",     // 服务进程启动目录（新会话不选项目时的落点）
  models: [],         // /api/models 列表（模型选择浮层数据源）
  modelSpec: "",      // 当前模型 spec（provider/id）
  thinking: "",       // 当前思考级别（low/high/xhigh）
  // sessionKind is "" for a user session, "remote" for a slave's remote-task
  // session; sessionSourceName labels the node that dispatched it (the UIs
  // show it on the user message cards instead of "user").
  sessionKind: "",
  sessionSourceName: "",
  sessionSourcePeer: "",
  // Input history: submitted messages recalled with ArrowUp/Down (newest
  // first); historyIdx -1 = not browsing (showing the draft).
  history: [],
  historyIdx: -1,
  historyDraft: "",
  // msgEls maps committed message objects to their DOM node, so a tool
  // result can re-render the assistant card it belongs to.
  msgEls: new Map(),
  // pendingUploads are staged uploads (POST /api/uploads) waiting to be sent
  // with the next message: { id, name, size, mimeType }.
  pendingUploads: [],
  // 转录分片加载（caps.paging 门控）：msgOffset 是本地窗口之前的服务端消息数；
  // userOffset 是其中 user 消息数（turn/edit 对齐全量转录序号的补齐量）
  msgOffset: 0,
  loadingEarlier: false,
  userOffset: 0,
  advisorView: null,  // /api/status 的顾问视图（enabled/mode/stats），null = 未启用
};

/* ---------------- auth ---------------- */
function init() {
  if (caps.permPolicy) {
    // ⛨ 权限策略 tab：桌面能力，注入而非写死在共享 HTML 里
    const btn = document.createElement("button");
    btn.className = "settings-tab";
    btn.dataset.tab = "perm";
    btn.textContent = "⛨ 权限策略";
    document.querySelector(".settings-tabs").appendChild(btn);
  }
  if (!caps.auth) {
    // 桌面端无登录页：本机进程即可信调用方，直接进应用
    enterApp();
    return;
  }
  // The login form must be wired before any login is attempted: bindEvents
  // only runs after a successful login, so without this the manual login
  // page's submit would just reload the page.
  $("#login-form").addEventListener("submit", (e) => {
    e.preventDefault();
    doLogin($("#token-input").value.trim());
  });

  const tok = new URLSearchParams(location.search).get("token");
  if (tok) {
    history.replaceState(null, "", location.pathname);
    doLogin(tok.trim());
    return;
  }
  api("/api/status", { credentials: "same-origin" })
    .then((r) => (r.ok ? enterApp() : showLogin()))
    .catch(showLogin);
}

function showLogin() {
  $("#login").classList.remove("hidden");
  $("#token-input").focus();
}

function doLogin(token) {
  const btn = $("#login-btn");
  btn.disabled = true;
  api("/api/auth/login", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    credentials: "same-origin",
    body: JSON.stringify({ token }),
  })
    .then((r) => r.json())
    .then((j) => {
      if (j.ok) {
        enterApp();
      } else {
        throw new Error(j.error || "登录失败");
      }
    })
    .catch((e) => {
      $("#login-error").textContent = String(e.message || e);
      $("#login-error").classList.remove("hidden");
    })
    .finally(() => (btn.disabled = false));
}

/* ---------------- entry ---------------- */
function enterApp() {
  $("#login").classList.add("hidden");
  $("#app").classList.remove("hidden");
  // 窄屏默认收起覆盖式侧栏，避免一进来就盖住对话区
  if (isNarrow()) $("#app").classList.add("sb-collapsed");
  bindEvents();
  loadModels();
  loadSession();
  populateSessions();
  connectWS();
  fetchStatus(); // 进场立即拉一次状态（cwd/模型/思考级别）
  checkSetup(); // 首跑配置检测：无可用模型出向导，有模型没默认模型出横幅
  // 周期刷新状态：提供商卡住/流自愈结束这类没有事件驱动的变化也能及时反映到 UI，
  // 避免看起来"假死"。
  setInterval(fetchStatus, 5000);
}

function bindEvents() {

  const input = $("#input");
  input.addEventListener("keydown", (e) => {
    // Ignore Enter used to confirm an IME candidate (Chinese input): e.isComposing
    // is the modern signal, keyCode 229 the legacy one.
    if (e.key === "Enter" && !e.shiftKey && !e.isComposing && e.keyCode !== 229) {
      e.preventDefault();
      sendMessage();
      return;
    }
    if (e.key === "ArrowUp" || e.key === "ArrowDown") {
      // In a multi-line input the arrows move the cursor between lines; only a
      // single-line input uses them for history recall (matches the TUI).
      if (input.value.includes("\n")) return;
      e.preventDefault();
      recallHistory(e.key === "ArrowUp" ? -1 : 1);
    }
  });
  input.addEventListener("input", () => resizeInput(input));
  $("#send-btn").addEventListener("click", sendMessage);
  // 附件：📎 选择、输入框粘贴、拖拽到输入区
  // ＋菜单：附件 / 技能（对齐桌面端左下角 + 唤起的添加面板）；粘贴附件图片
  // 走输入框的 paste 监听，不在此列。
  $("#attach-btn").addEventListener("click", (e) => {
    e.stopPropagation();
    openAddMenu(e.currentTarget);
  });
  $("#file-input").addEventListener("change", (e) => {
    uploadFiles(e.target.files);
    e.target.value = ""; // 允许连续选择同一文件
  });
  // Skills 面板的 zip 安装入口（input 挂在 composer 下，全局绑定一次）
  $("#skill-zip-input").addEventListener("change", (e) => {
    installSkillZip(e.target.files[0]);
    e.target.value = "";
  });
  input.addEventListener("paste", (e) => {
    if (e.clipboardData && e.clipboardData.files.length) {
      e.preventDefault();
      uploadFiles(e.clipboardData.files);
    }
  });
  const composer = $("#composer");
  composer.addEventListener("dragover", (e) => {
    e.preventDefault();
    composer.classList.add("drag-over");
  });
  composer.addEventListener("dragleave", () => composer.classList.remove("drag-over"));
  composer.addEventListener("drop", (e) => {
    e.preventDefault();
    composer.classList.remove("drag-over");
    if (e.dataTransfer && e.dataTransfer.files.length) uploadFiles(e.dataTransfer.files);
  });
  $("#abort-btn").addEventListener("click", () => {
    api("/api/abort", { method: "POST" })
      .then((r) => {
        if (r.ok) {
          $("#abort-btn").classList.add("hidden");
          setStatusText("已发送中断");
        } else {
          // 只读（403）或运行已结束（409）：刷新状态让按钮状态恢复正确。
          setStatusText(r.status === 403 ? "无法中断：会话只读，请先接管" : "中断失败：运行可能已结束", true);
          fetchStatus();
        }
      })
      .catch(() => {});
  });
  // 上下文容量 hover 面板（悬停显示，移开即收）
  const ctxBtn = $("#ctx-btn");
  ctxBtn.addEventListener("mouseenter", () => {
    clearTimeout(state.ctxHideTimer);
    showCtxPanel();
  });
  ctxBtn.addEventListener("mouseleave", () => {
    state.ctxHideTimer = setTimeout(hideCtxPanel, 220);
  });

  // 设置中心：模型 / MCP / 技能 三个 tab（MCP 面板的按钮走事件委托）
  $("#settings-btn").addEventListener("click", () => openSettings());
  $("#settings-close").addEventListener("click", () => $("#settings").classList.add("hidden"));
  for (const tab of document.querySelectorAll(".settings-tab")) {
    tab.addEventListener("click", () => openSettings(tab.dataset.tab));
  }
  $("#settings-body").addEventListener("click", onMcpAction);
  // 设置导航底部：Mesh / 重载 / 登出
  $("#nav-reload").addEventListener("click", () => {
    api("/api/reload", { method: "POST" })
      .then((r) => {
        setStatusText(r.ok ? "已重载 models/auth/permission 配置" : "重载失败", !r.ok);
        // models.json 变更后同步选择器数据源（思考档位菜单按 thinkingLevels 动态）
        if (r.ok) loadModels();
      })
      .catch(() => setStatusText("重载配置失败", true));
  });
  if (caps.auth) {
    $("#nav-logout").addEventListener("click", async () => {
      try { await api("/api/auth/logout", { method: "POST" }); } catch (_) {}
      location.reload();
    });
  }
  // 添加/编辑模型弹窗
  $("#model-form-close").addEventListener("click", () => $("#model-form").classList.add("hidden"));
  $("#mf-cancel").addEventListener("click", () => $("#model-form").classList.add("hidden"));
  $("#model-form").addEventListener("click", (e) => {
    if (e.target === $("#model-form")) $("#model-form").classList.add("hidden");
  });
  // 添加供应商向导：右上关闭与点击遮罩关闭
  $("#pw-close").addEventListener("click", closeProviderWizard);
  $("#provider-wizard").addEventListener("click", (e) => {
    if (e.target === $("#provider-wizard")) closeProviderWizard();
  });
  // 模型表单：供应商标识失焦按目录带入；API 格式手动改动后不再覆盖；
  // 任何控件输入即清除错误态
  $("#mf-provider").addEventListener("blur", () => {
    if (!$("#model-form").classList.contains("hidden") && !mfEditing) maybePrefillFromCatalog();
  });
  $("#mf-api").addEventListener("change", () => (mfApiTouched = true));
  for (const el of document.querySelectorAll("#model-form input, #model-form .ui-select")) {
    el.addEventListener("input", () => setFieldError(el, false));
    el.addEventListener("change", () => setFieldError(el, false));
  }
  // Composer 底行：思考级别 / 模型选择菜单，触发器交给共享控件层接管
  attachMenu($("#thinking-btn"), thinkingMenuOpts());
  attachMenu($("#model-btn"), modelMenuOpts());
  // 点击浮层外任意处关闭
  document.addEventListener("click", closePopovers);
  // Session sidebar: collapse/expand, new session, item open/delete.
  $("#sidebar-toggle").addEventListener("click", toggleSidebar);
  $("#sb-collapse").addEventListener("click", toggleSidebar);
  // 移动端：点击遮罩收起覆盖式侧栏（桌面端遮罩 display:none，不会命中）
  $("#sb-backdrop").addEventListener("click", toggleSidebar);
  // 新建会话：独立窗口，选项目目录 + 首条消息
  $("#sb-new").addEventListener("click", () => {
    closeSidebar();
    openNewTask();
  });
  // Delegate clicks on session items (open) and their delete buttons.
  $("#sess-list").addEventListener("click", async (e) => {
    const del = e.target.closest(".si-del");
    if (del) {
      const id = del.dataset.id;
      if (!(await confirmDialog("确定删除该会话？此操作不可恢复。", { danger: true, confirmText: "删除" }))) return;
      api("/api/session/delete", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ id }),
      })
        .then((r) => {
          if (!r.ok) {
            return r.json().then((j) => {
              throw new Error(j.error || "删除会话失败");
            });
          }
          setStatusText("已删除会话");
          populateSessions();
        })
        .catch((e) => setStatusText(String(e.message || e), true));
      return;
    }
    const item = e.target.closest(".sess-item[data-id]");
    if (!item || item.classList.contains("current") || state.switching) return;
    closeSidebar();
    state.switching = true;
    item.classList.add("loading");
    setStatusText("正在切换会话…");
    api("/api/session/switch", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ id: item.dataset.id }),
    })
      .then((r) => {
        if (!r.ok) {
          return r.json().then((j) => {
            throw new Error(j.error || "切换会话失败");
          });
        }
        // Success path: the loading state clears on the session_reset
        // broadcast (resetWebConversation), which fires once the server has
        // actually opened the target session.
      })
      .catch((e) => {
        clearSwitching();
        setStatusText(String(e.message || e), true);
      });
  });

  // Permission modal buttons.
  $("#perm-allow-once").addEventListener("click", () => permResponse({ allowOnce: true }));
  $("#perm-allow-always").addEventListener("click", () => permResponse({ allowAlways: true }));
  $("#perm-deny").addEventListener("click", () => permResponse({ deny: true }));

  // Remote-task question modal.
  $("#question-submit").addEventListener("click", submitQuestion);
  $("#question-input").addEventListener("keydown", (e) => {
    // 与主输入框一致：忽略 IME 选词回车（isComposing / keyCode 229）
    if (e.key === "Enter" && !e.shiftKey && !e.isComposing && e.keyCode !== 229) {
      e.preventDefault();
      submitQuestion();
    }
  });

  // Force takeover of the current session's write control.
  $("#takeover-btn").addEventListener("click", takeoverControl);
}

function toggleSidebar() {
  $("#app").classList.toggle("sb-collapsed");
}

// 窄屏（移动端）侧栏是覆盖层：进入时默认收起，切换/新建会话后也自动收起，
// 避免盖住对话区；桌面端 docked 侧栏不受影响。
function isNarrow() {
  return window.matchMedia("(max-width: 720px)").matches;
}
function closeSidebar() {
  if (isNarrow()) $("#app").classList.add("sb-collapsed");
}

/* ---------------- session sidebar ---------------- */
function populateSessions() {
  api("/api/sessions", { credentials: "same-origin" })
    .then((r) => r.json())
    .then((j) => {
      const list = $("#sess-list");
      list.textContent = "";
      const sessions = (j.sessions || []).slice(0, 50); // newest first
      // 用户自己的会话与无人值守 fork（远端任务/定时任务）分开：后者折叠成
      // 分组，不占正常列表但保留查看入口
      const userSess = sessions.filter((s) => s.kind !== "remote" && s.kind !== "automation");
      const remoteSess = sessions.filter((s) => s.kind === "remote");
      const autoSess = sessions.filter((s) => s.kind === "automation");

      const makeItem = (s) => {
        const item = document.createElement("div");
        item.className = "sess-item" + (s.id === state.sessionId ? " current" : "");
        item.dataset.id = s.id;
        item.title = "#" + s.id.slice(0, 8) + " · " + (s.cwd || "");

        const preview = document.createElement("div");
        preview.className = "si-preview" + (s.firstMessage ? "" : " muted");
        preview.textContent = s.firstMessage || "（无消息）";
        item.appendChild(preview);

        const meta = document.createElement("div");
        meta.className = "si-meta";
        const idSpan = document.createElement("span");
        idSpan.textContent = "#" + s.id.slice(0, 8);
        const cnt = document.createElement("span");
        cnt.textContent = s.messageCount + " 条";
        const when = document.createElement("span");
        when.textContent = fmtTime(s.timestamp);
        meta.appendChild(idSpan);
        meta.appendChild(cnt);
        meta.appendChild(when);
        const cwdSpan = document.createElement("span");
        cwdSpan.className = "si-cwd";
        cwdSpan.textContent = shortCwd(s.cwd);
        cwdSpan.title = s.cwd || "";
        meta.appendChild(cwdSpan);
        item.appendChild(meta);

        const del = document.createElement("button");
        del.className = "si-del";
        del.textContent = "✕";
        del.title = "删除会话";
        del.dataset.id = s.id;
        if (s.id === state.sessionId) {
          del.title = "不能删除当前会话";
          del.disabled = true;
        }
        item.appendChild(del);
        return item;
      };

      if (!userSess.length && !remoteSess.length) {
        const empty = document.createElement("div");
        empty.className = "muted";
        empty.textContent = "暂无历史会话";
        list.appendChild(empty);
        return;
      }

      // 按项目（会话 cwd）分组，对齐桌面端侧栏；组内保持时间倒序，
      // 当前会话所在项目组默认展开并置顶。
      const groups = new Map();
      for (const s of userSess) {
        const key = s.cwd || "";
        if (!groups.has(key)) groups.set(key, []);
        groups.get(key).push(s);
      }
      const entries = [...groups.entries()].sort((a, b) => {
        const ca = a[0] === state.cwd, cb = b[0] === state.cwd;
        if (ca !== cb) return ca ? -1 : 1;
        return b[1][0].timestamp - a[1][0].timestamp;
      });
      const folderSvg = '<svg viewBox="0 0 24 24" width="14" height="14" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2Z"/></svg>';
      const plusSvg = '<svg viewBox="0 0 24 24" width="14" height="14" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round"><path d="M12 5v14M5 12h14"/></svg>';
      const trashSvg = '<svg viewBox="0 0 24 24" width="14" height="14" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 6h18M8 6V4h8v2M6 6l1 14h10l1-14"/></svg>';
      // 清空指定工作目录下的全部会话（当前会话除外），逐条走既有删除接口
      const clearGroup = async (cwd) => {
        const label = cwd ? cwd.split("/").filter(Boolean).pop() : "未知目录";
        const ok = await confirmDialog(`确定清空「${label}」目录下的全部会话？当前会话会保留，此操作不可恢复。`, { danger: true, confirmText: "清空" });
        if (!ok) return;
        try {
          const r = await api("/api/sessions", { credentials: "same-origin" });
          const j = await r.json();
          const ids = (j.sessions || [])
            .filter((s) => (s.cwd || "") === cwd && s.kind !== "remote" && s.kind !== "automation" && s.id !== state.sessionId)
            .map((s) => s.id);
          let failed = 0;
          for (const id of ids) {
            const dr = await api("/api/session/delete", {
              method: "POST",
              headers: { "Content-Type": "application/json" },
              body: JSON.stringify({ id }),
            });
            if (!dr.ok) failed++;
          }
          setStatusText(failed ? `已清空，${failed} 个会话删除失败` : `已清空「${label}」目录会话`);
          populateSessions();
        } catch (err) {
          setStatusText(String(err.message || err), true);
        }
      };
      for (const [cwd, items] of entries) {
        const proj = document.createElement("details");
        proj.className = "proj-group" + (cwd === state.cwd ? " current" : "");
        proj.open = cwd === state.cwd || entries.length === 1;
        const sum = document.createElement("summary");
        sum.title = cwd || "";
        const icon = document.createElement("span");
        icon.className = "proj-icon";
        icon.innerHTML = folderSvg;
        sum.appendChild(icon);
        const nm = document.createElement("span");
        nm.className = "proj-name";
        nm.textContent = cwd ? cwd.split("/").filter(Boolean).pop() : "未知目录";
        sum.appendChild(nm);
        const actions = document.createElement("span");
        actions.className = "proj-actions";
        const add = document.createElement("button");
        add.className = "proj-add";
        add.title = "新建任务";
        add.innerHTML = plusSvg;
        add.addEventListener("click", (e) => {
          e.preventDefault(); // 不收起分组
          e.stopPropagation();
          closeSidebar();
          newSessionIn(cwd);
        });
        actions.appendChild(add);
        if (items.some((s) => s.id !== state.sessionId)) {
          const clear = document.createElement("button");
          clear.className = "proj-add proj-clear";
          clear.title = "清空该目录全部会话";
          clear.innerHTML = trashSvg;
          clear.addEventListener("click", (e) => {
            e.preventDefault();
            e.stopPropagation();
            closeSidebar();
            clearGroup(cwd);
          });
          actions.appendChild(clear);
        }
        sum.appendChild(actions);
        proj.appendChild(sum);
        for (const s of items) proj.appendChild(makeItem(s));
        list.appendChild(proj);
      }

      if (remoteSess.length) {
        const head = document.createElement("div");
        head.className = "sess-remote-head";
        head.textContent = "远端任务会话 (" + remoteSess.length + ")";
        head.title = "点击展开/收起由远端任务创建的会话";
        const box = document.createElement("div");
        box.className = "sess-remote hidden";
        for (const s of remoteSess) box.appendChild(makeItem(s));
        head.addEventListener("click", () => box.classList.toggle("hidden"));
        list.appendChild(head);
        list.appendChild(box);
      }

      if (autoSess.length) {
        const head = document.createElement("div");
        head.className = "sess-remote-head";
        head.textContent = "定时任务会话 (" + autoSess.length + ")";
        head.title = "点击展开/收起由定时任务创建的会话";
        const box = document.createElement("div");
        box.className = "sess-remote hidden";
        for (const s of autoSess) box.appendChild(makeItem(s));
        head.addEventListener("click", () => box.classList.toggle("hidden"));
        list.appendChild(head);
        list.appendChild(box);
      }
    })
    .catch(() => {});
}

function fmtTime(ts) {
  if (!ts) return "";
  const d = new Date(ts);
  const now = new Date();
  const sameDay = d.toDateString() === now.toDateString();
  const hm = String(d.getHours()).padStart(2, "0") + ":" + String(d.getMinutes()).padStart(2, "0");
  if (sameDay) return hm;
  return `${d.getMonth() + 1}-${String(d.getDate()).padStart(2, "0")} ${hm}`;
}

function shortCwd(cwd) {
  if (!cwd) return "";
  const parts = cwd.split("/").filter(Boolean);
  return "…" + parts.slice(-1)[0];
}

// resetWebConversation clears the local transcript after a session switch or
// /new broadcast, so every connected tab reloads the active session.
function resetWebConversation() {
  clearSwitching();
  state.messages = [];
  clearStreaming();
  clearToolChips();
  loadSession();
  fetchStatus();
  populateSessions();
}

// clearSwitching drops the session-switch affordances: the item spinner and
// the guard that blocks double-submits while a switch is in flight.
function clearSwitching() {
  state.switching = false;
  for (const el of document.querySelectorAll(".sess-item.loading")) {
    el.classList.remove("loading");
  }
}

function permResponse(response) {
  const ask = state.permAsk;
  state.permAsk = null;
  $("#perm").classList.add("hidden");
  if (!ask) return;
  // 应答走平台适配层（web: WS 优先 + REST 兜底；desktop: PermissionAnswer 绑定）；
  // 404/409 = 询问已过期
  answerPermission(ask.id, response).then((res) => {
    if (res.ok) return;
    setStatusText(
      res.expired ? "权限询问已失效（断线期间过期）"
        : res.error ? "权限应答发送失败: " + res.error
        : "权限应答失败",
      true
    );
  });
}

// showQuestion surfaces a pending remote-task question (the master's bridge
// is blocking on the answer). The reply is posted to /api/question/answer and
// routed to the waiting bridge out-of-band.
function showQuestion(m) {
  const q = m.question || {};
  state.question = q;
  const el = $("#question-detail");
  el.textContent = "";
  const pre = document.createElement("pre");
  pre.textContent =
    (q.prompt || "") + "\n\n" +
    (q.from ? "来源节点: " + q.from + "\n" : "") +
    (q.task ? "任务: " + q.task + "\n" : "");
  el.appendChild(pre);
  $("#question-input").value = "";
  $("#question").classList.remove("hidden");
  $("#question-input").focus();
}

function submitQuestion() {
  const q = state.question;
  const text = $("#question-input").value.trim();
  if (!q || !text) return;
  state.question = null;
  $("#question").classList.add("hidden");
  api("/api/question/answer", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ id: q.id, text }),
  }).catch((e) => setStatusText(String(e.message || e), true));
}

/* ---------------- turn editing ---------------- */
// userSeqOf returns the ordinal (0-based) of msg among user messages in the
// loaded window; add state.userOffset to get the server-side (whole
// transcript) ordinal used by turn/edit.
function userSeqOf(msg) {
  let seq = 0;
  for (const m of state.messages) {
    if (m === msg) return seq;
    if (m.role === "user") seq++;
  }
  return -1;
}

// startEditUserMessage swaps a user message body for an inline editor.
function startEditUserMessage(wrap, msg) {
  const seq = userSeqOf(msg);
  if (seq < 0) return;
  const body = wrap.querySelector(".body");
  body.textContent = "";
  const box = document.createElement("div");
  box.className = "msg-editor";
  const ta = document.createElement("textarea");
  ta.value = plainText(normalizeContent(msg.content));
  ta.rows = 3;
  const btns = document.createElement("div");
  btns.className = "msg-editor-btns";
  const save = document.createElement("button");
  save.textContent = "保存并重新执行";
  const cancel = document.createElement("button");
  cancel.textContent = "取消";
  btns.appendChild(save);
  btns.appendChild(cancel);
  box.appendChild(ta);
  box.appendChild(btns);
  body.appendChild(box);
  ta.focus();
  save.addEventListener("click", () => {
    const text = ta.value.trim();
    if (!text) {
      setStatusText("消息不能为空", true);
      return;
    }
    saveEdit(seq, text);
  });
  cancel.addEventListener("click", () => renderAll());
}

// saveEdit rewinds to the seq-th user message (dropping it and everything
// after) and asks the server to re-run with the edited text. The truncation
// is applied optimistically so the incoming stream appends to the rewritten
// transcript; a failed request reloads the server truth.
function saveEdit(seq, text) {
  // 服务端 RewriteTurn 按全量转录数用户消息，本地只有尾部窗口：提交前补上
  // 窗口之前的用户消息数，否则翻页加载过后编辑会错位回退到更早的回合
  const globalSeq = (state.userOffset || 0) + seq;
  let idx = -1;
  let seen = 0;
  for (let i = 0; i < state.messages.length; i++) {
    if (state.messages[i].role === "user") {
      if (seen === seq) {
        idx = i;
        break;
      }
      seen++;
    }
  }
  if (idx < 0) {
    setStatusText("消息位置无效", true);
    return;
  }
  state.messages = state.messages.slice(0, idx);
  clearStreaming();
  clearToolChips();
  renderAll();
  api("/api/turn/edit", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    credentials: "same-origin",
    body: JSON.stringify({ seq: globalSeq, text }),
  })
    .then((r) => {
      if (!r.ok) {
        return r.json().then((j) => {
          throw new Error(j.error || "编辑失败");
        });
      }
    })
    .catch((e) => {
      setStatusText(String(e.message || e), true);
      loadSession(); // restore server truth on failure
    });
}

/* ---------------- session stats ---------------- */
// 上下文容量 hover 面板：悬停按钮弹出、移开即收（对齐桌面端交互）
function showCtxPanel() {
  let panel = document.getElementById("ctx-panel");
  if (!panel) {
    panel = document.createElement("div");
    panel.id = "ctx-panel";
    panel.className = "ctx-panel";
    panel.addEventListener("mouseenter", () => clearTimeout(state.ctxHideTimer));
    panel.addEventListener("mouseleave", () => {
      state.ctxHideTimer = setTimeout(hideCtxPanel, 220);
    });
    document.body.appendChild(panel);
  }
  panel.classList.remove("hidden");
  const btn = $("#ctx-btn");
  const r = btn.getBoundingClientRect();
  panel.style.left = Math.max(8, r.right - 360) + "px";
  panel.style.top = Math.max(8, r.top - panel.offsetHeight - 8) + "px";
  panel.textContent = "加载中…";
  api("/api/stats", { credentials: "same-origin" })
    .then((r2) => r2.json())
    .then((st) => {
      renderCtxPanel(panel, st);
      const rect = btn.getBoundingClientRect();
      panel.style.left = Math.max(8, rect.right - 360) + "px";
      panel.style.top = Math.max(8, rect.top - panel.offsetHeight - 8) + "px";
    })
    .catch(() => {
      panel.textContent = "加载统计失败";
    });
}

function hideCtxPanel() {
  const panel = document.getElementById("ctx-panel");
  if (panel) panel.classList.add("hidden");
}

function renderCtxPanel(panel, st) {
  panel.textContent = "";
  // 上下文用量：优先后端字段，回退本地最后一条 usage
  let ctxTokens = st.contextTokens || 0;
  let ctxWindow = st.contextWindow || 0;
  if (!ctxTokens) {
    for (let i = state.messages.length - 1; i >= 0; i--) {
      const u = state.messages[i] && state.messages[i].usage;
      if (u && (u.input || u.cacheRead)) {
        ctxTokens = (u.input || 0) + (u.cacheRead || 0);
        break;
      }
    }
  }
  if (!ctxWindow) {
    const cur = (state.models || []).find((m) => m.spec === state.modelSpec);
    ctxWindow = cur ? cur.contextWindow : 0;
  }
  const pct = ctxWindow ? (ctxTokens / ctxWindow) * 100 : 0;

  const head = document.createElement("div");
  head.className = "ctx-head";
  const title = document.createElement("span");
  title.className = "ctx-title";
  title.textContent = "上下文容量";
  head.appendChild(title);
  const num = document.createElement("span");
  num.className = "ctx-num";
  num.textContent = ctxWindow
    ? `${fmtNum(ctxTokens)} / ${fmtNum(ctxWindow)}（${pct.toFixed(1)}%）`
    : `${fmtNum(ctxTokens)} tokens`;
  head.appendChild(num);
  panel.appendChild(head);

  const bar = document.createElement("div");
  bar.className = "ctx-bar";
  const fill = document.createElement("div");
  fill.className = "ctx-fill";
  fill.style.width = Math.min(100, pct).toFixed(1) + "%";
  bar.appendChild(fill);
  panel.appendChild(bar);

  const row = (k, v) => {
    const r = document.createElement("div");
    r.className = "ctx-row";
    const kk = document.createElement("span");
    kk.textContent = k;
    const vv = document.createElement("span");
    vv.textContent = v;
    r.appendChild(kk);
    r.appendChild(vv);
    return r;
  };
  panel.appendChild(row("消息", `${st.messages}（用户 ${st.userMessages} / 助手 ${st.assistantMessages} / 工具 ${st.toolMessages}）`));
  panel.appendChild(row("平均缓存命中率", (st.cacheHitPct || 0).toFixed(1) + "%"));
  panel.appendChild(row("输入", fmtNum(st.inputTokens)));
  panel.appendChild(row("输出", fmtNum(st.outputTokens)));
  panel.appendChild(row("累计花费", (st.currency || "$") + st.cost.toFixed(4)));
  if (st.cwd) panel.appendChild(row("目录", st.cwd));

  const foot = document.createElement("div");
  foot.className = "ctx-foot";
  const compact = document.createElement("button");
  compact.textContent = "▦ 压缩上下文";
  compact.title = "压缩历史，降低上下文占用";
  compact.addEventListener("click", () => {
    compact.disabled = true;
    api("/api/compact", { method: "POST" })
      .then(() => setStatusText("已发起上下文压缩"))
      .catch(() => setStatusText("压缩失败", true))
      .finally(() => (compact.disabled = false));
  });
  foot.appendChild(compact);
  panel.appendChild(foot);
}

/* ---------------- mesh network ---------------- */
// peerNames caches peer id → node name from the latest /api/mesh fetch, so
// remote-task cards can show "nas-code" instead of a bare peer id.
const peerNames = new Map();

function openMesh() {
  const body = $("#settings-body");
  body.textContent = "";
  const loading = document.createElement("div");
  loading.className = "loading-line";
  loading.textContent = "加载中…";
  body.appendChild(loading);
  api("/api/mesh", { credentials: "same-origin" })
    .then((r) =>
      r.status === 404
        ? Promise.reject(new Error("mesh 未启用（需 -tags mesh 构建并 --mesh 启动）"))
        : r.json()
    )
    .then((m) => {
      peerNames.clear();
      for (const p of m.peers || []) {
        if (p && p.id && p.profile && p.profile.name) peerNames.set(p.id, p.profile.name);
      }
      if (state.settingsTab !== "mesh") return;
      renderMeshModal(body, m);
    })
    .catch((e) => {
      body.textContent = String(e.message || e);
    });
}

// sessionPeerName resolves a node name for a peer id ("" when unknown).
function sessionPeerName(peer) {
  return peerNames.get(peer) || "";
}

function renderMeshModal(body, m) {
  body.textContent = "";
  body.appendChild(meshNodeCard(m.self || {}, true, null, m.addrs || []));

  const peers = m.peers || [];
  const sec = document.createElement("div");
  sec.className = "mesh-section";
  const sh = document.createElement("div");
  sh.className = "mesh-section-title";
  sh.textContent = peers.length ? "节点 " + peers.length + " 个" : "无已连接节点";
  sec.appendChild(sh);
  for (const p of peers) sec.appendChild(meshNodeCard(p.profile || {}, false, p, p.addrs || []));
  body.appendChild(sec);

  const tasks = m.tasks || [];
  const tsec = document.createElement("div");
  tsec.className = "mesh-section";
  const th = document.createElement("div");
  th.className = "mesh-section-title";
  th.textContent = tasks.length ? "在途远端任务 " + tasks.length + " 个" : "无在途远端任务";
  tsec.appendChild(th);
  for (const t of tasks) tsec.appendChild(meshTaskCard(t));
  body.appendChild(tsec);
}

function meshNodeCard(profile, isSelf, peer, addrs) {
  const card = document.createElement("div");
  card.className = "mesh-node" + (isSelf ? " self" : "");
  const head = document.createElement("div");
  head.className = "mesh-node-head";
  const name = document.createElement("span");
  name.className = "mesh-node-name";
  name.textContent = (profile.name || "(unnamed)") + (isSelf ? "  · 本节点" : "");
  head.appendChild(name);
  if (profile.peerId) {
    const id = document.createElement("span");
    id.className = "mesh-node-id";
    id.textContent = profile.peerId.slice(0, 12);
    id.title = profile.peerId;
    head.appendChild(id);
  }
  card.appendChild(head);

  // 徽标行：任务接受态 / 负载 / 延迟 / 版本 / 平台
  const meta = document.createElement("div");
  meta.className = "mesh-node-meta";
  const acc = document.createElement("span");
  acc.className = "mesh-badge " + (profile.accepting ? "ok" : "no");
  acc.textContent = profile.accepting ? "接受任务" : "不接受任务";
  meta.appendChild(acc);
  if (profile.maxLoad || profile.load) {
    meta.appendChild(meshMetaSpan("负载 " + (profile.load || 0) + "/" + (profile.maxLoad || 0)));
  }
  if (peer && peer.latency) {
    meta.appendChild(meshMetaSpan("延迟 " + meshFmtMs(peer.latency)));
  }
  if (profile.version) {
    meta.appendChild(meshMetaSpan("v" + profile.version));
  }
  if (profile.os || profile.arch) {
    meta.appendChild(meshMetaSpan([profile.os, profile.arch].filter(Boolean).join("/")));
  }
  card.appendChild(meta);

  // 角色与能力
  const roles = profile.roles || [];
  if (roles.length) {
    const chips = document.createElement("div");
    chips.className = "mesh-chip-row";
    chips.textContent = "roles: " + roles.join(", ");
    card.appendChild(chips);
  }
  if (peer && peer.caps && peer.caps.length) {
    const chips = document.createElement("div");
    chips.className = "mesh-chip-row";
    chips.textContent = "caps: " + peer.caps.join(", ");
    card.appendChild(chips);
  }

  // 明细行：模型 / 可用模型 / 工具 / 技能 / MCP / 工作目录
  const info = document.createElement("div");
  info.className = "mesh-node-info";
  const addInfo = (k, v, title) => {
    const r = document.createElement("div");
    r.className = "mesh-info-row";
    const kk = document.createElement("span");
    kk.className = "mesh-info-k";
    kk.textContent = k;
    const vv = document.createElement("span");
    vv.className = "mesh-info-v";
    vv.textContent = v;
    if (title) vv.title = title;
    r.appendChild(kk);
    r.appendChild(vv);
    info.appendChild(r);
  };
  if (profile.model) addInfo("当前模型", profile.model);
  if (profile.models && profile.models.length) {
    addInfo("可用模型", profile.models.length + " 个: " + profile.models.join(", "), profile.models.join("\n"));
  }
  if (profile.tools && profile.tools.length) addInfo("工具", profile.tools.length + " 个: " + profile.tools.join(", "), profile.tools.join("\n"));
  if (profile.skills && profile.skills.length) addInfo("技能", profile.skills.length + " 个: " + profile.skills.join(", "), profile.skills.join("\n"));
  if (profile.mcp && profile.mcp.length) addInfo("MCP", profile.mcp.length + " 个端点");
  if (profile.cwds && profile.cwds.length) addInfo("工作目录", profile.cwds.join(", "));
  if (addrs && addrs.length) {
    addInfo(isSelf ? "监听地址" : "地址", addrs[0] + (addrs.length > 1 ? `（共 ${addrs.length} 个）` : ""), addrs.join("\n"));
  }
  if (info.childNodes.length) card.appendChild(info);

  return card;
}

// meshMetaSpan 徽标行里的单个补充信息
function meshMetaSpan(text) {
  const el = document.createElement("span");
  el.className = "mesh-muted";
  el.textContent = text;
  return el;
}

// meshFmtMs 把 ns 时长格式化为可读延迟
function meshFmtMs(ns) {
  const ms = ns / 1e6;
  return ms >= 100 ? Math.round(ms) + "ms" : ms.toFixed(1) + "ms";
}

function meshTaskCard(t) {
  const card = document.createElement("div");
  card.className = "mesh-task";
  // 头部一行：任务号 + 状态徽标 + 节点；progress 单独成块并钳制高度，
  // 避免长结果把面板撑爆。
  const head = document.createElement("div");
  head.className = "mesh-task-head";
  if (t.taskId) {
    const id = document.createElement("span");
    id.className = "mesh-task-id";
    id.textContent = t.taskId.slice(0, 12);
    head.appendChild(id);
  }
  const st = document.createElement("span");
  st.className = "mesh-badge " + remoteTaskBadgeClass(t.status);
  st.textContent = remoteTaskStatusLabels[t.status] || t.status || "";
  head.appendChild(st);
  if (t.peer) {
    const peer = document.createElement("span");
    peer.className = "mesh-muted";
    peer.textContent = sessionPeerName(t.peer) || t.peer.slice(0, 12);
    peer.title = t.peer;
    head.appendChild(peer);
  }
  card.appendChild(head);
  if (t.progress) {
    const prog = document.createElement("div");
    prog.className = "mesh-task-progress";
    prog.textContent = t.progress;
    prog.title = "点击展开/收起";
    prog.addEventListener("click", () => prog.classList.toggle("expanded"));
    card.appendChild(prog);
  }
  return card;
}

function fmtNum(n) {
  if (!n) return "0";
  if (n < 1000) return String(n);
  if (n < 10000) return (n / 1000).toFixed(1) + "k";
  if (n < 1000000) return Math.round(n / 1000) + "k";
  return (n / 1e6).toFixed(1) + "M";
}

function openMcp() {
  const body = $("#settings-body");
  body.textContent = "";
  const loading = document.createElement("div");
  loading.className = "loading-line";
  loading.textContent = "加载中…";
  body.appendChild(loading);
  Promise.all([
    api("/api/mcp", { credentials: "same-origin" }),
    api("/api/session/mcp", { credentials: "same-origin" }),
  ])
    .then(([srvRes, sessRes]) =>
      Promise.all([
        srvRes.status === 404 ? null : srvRes.json(),
        sessRes.ok ? sessRes.json() : null,
      ])
    )
    .then(([srv, sess]) => {
      if (state.settingsTab !== "mcp") return;
      renderMcpModal(body, srv, sess);
    })
    .catch((e) => {
      if (state.settingsTab !== "mcp") return;
      body.textContent = String(e.message || e);
    });
}

// onMcpAction is the single delegated click handler for every button rendered
// into the MCP panel (data-mcp-action + data-* parameters).
async function onMcpAction(e) {
  const btn = e.target.closest("[data-mcp-action]");
  if (!btn) return;
  const action = btn.dataset.mcpAction;
  btn.disabled = true;
  try {
    switch (action) {
      case "session-toggle": {
        const on = btn.dataset.value === "on";
        const r = await api("/api/session/mcp", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ enabled: on }),
        });
        if (r.status === 403) throw new Error((await r.json()).error || "远端任务会话不支持单独配置 MCP");
        if (r.status === 404) throw new Error("本进程没有可用的 MCP 工具组");
        if (!r.ok) throw new Error("设置失败");
        setStatusText(on ? "本会话 MCP 将在下次「重载」后启用" : "本会话 MCP 将在下次「重载」后停用");
        break;
      }
      case "session-apply":
        await applySessionMcp();
        break;
      case "server-reconnect": {
        const r = await api("/api/mcp/reconnect", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ server: btn.dataset.server || "" }),
        });
        if (!r.ok) throw new Error(((await r.json()) || {}).error || "重连失败");
        break;
      }
      case "server-enable":
      case "server-disable": {
        const r = await api(action === "server-enable" ? "/api/mcp/enable" : "/api/mcp/disable", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ server: btn.dataset.server || "" }),
        });
        if (!r.ok) throw new Error(((await r.json()) || {}).error || "操作失败");
        break;
      }
      case "server-direct-on":
      case "server-direct-off":
      case "server-autostart-on":
      case "server-autostart-off": {
        const kind = action.includes("direct") ? "direct" : "autostart";
        const on = action.endsWith("-on");
        const r = await api(`/api/mcp/servers/${encodeURIComponent(btn.dataset.server)}/${kind}`, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ enabled: on }),
        });
        if (!r.ok) throw new Error(((await r.json()) || {}).error || "设置失败");
        setStatusText(kind === "direct"
          ? (on ? "已提升为一等工具并重发到各会话" : "已改回代理模式")
          : (on ? "已开启自启（立即连接）" : "已关闭自启"));
        break;
      }
      case "server-remove": {
        if (!(await confirmDialog("从项目 .doge/mcp.json 删除服务器 " + btn.dataset.server + "？（全局/共享配置里的定义不受影响）", { danger: true, confirmText: "删除" }))) {
          btn.disabled = false;
          return;
        }
        const r = await api("/api/mcp/servers/" + encodeURIComponent(btn.dataset.server), { method: "DELETE" });
        if (!r.ok) throw new Error(((await r.json()) || {}).error || "删除失败");
        // 立即重建注册表：面板刷新后不再显示已删项（与导入后自动 reload 一致）
        const rl = await api("/api/mcp/reload", { method: "POST" });
        if (!rl.ok) {
          const e = ((await rl.json()) || {}).error;
          setStatusText("已删除 " + btn.dataset.server + "，但重新加载失败：" + (e || "未知错误"), true);
          btn.disabled = false;
          return;
        }
        setStatusText("已删除并重新加载：" + btn.dataset.server);
        break;
      }
      case "config-reload": {
        const r = await api("/api/mcp/reload", { method: "POST" });
        if (!r.ok) throw new Error(((await r.json()) || {}).error || "重新加载失败");
        setStatusText("已重新加载 MCP 配置");
        break;
      }
      case "config-import": {
        const ta = $("#mcp-import-json");
        // 逐级放宽的解析：严格 JSON → 清理富文本污染（BOM/零宽/智能引号）→ 允许尾逗号
        const strict = (ta.value || "").trim();
        const cleaned = strict
          .replace(/^[\uFEFF]/, "")
          .replace(/[\u200B-\u200D]/g, "")
          .replace(/[\u2018\u2019]/g, "'")
          .replace(/[\u201C\u201D]/g, '"');
        const lenient = cleaned.replace(/,\s*([}\]])/g, "$1");
        let parsed = null;
        let parseErr = null;
        for (const candidate of [strict, cleaned, lenient]) {
          try {
            parsed = JSON.parse(candidate);
            break;
          } catch (err) {
            parseErr = err;
          }
        }
        if (parsed === null) {
          const preview = cleaned.slice(0, 80).replace(/\n/g, " ");
          throw new Error("JSON 解析失败：" + (parseErr ? parseErr.message : "") + "；请检查引号/逗号。收到内容开头：" + preview);
        }
        if (!parsed || typeof parsed !== "object" || Array.isArray(parsed) || !Object.keys(parsed).length) {
          throw new Error("需要一个非空的 mcpServers 对象，如 {\"playwright\":{\"command\":\"npx\",\"args\":[]}}");
        }
        const r = await api("/api/mcp/servers", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(parsed),
        });
        if (!r.ok) throw new Error(((await r.json()) || {}).error || "导入失败");
        // 导入后立即重新加载配置并刷新面板（新 server 马上可见、可连）
        const rl = await api("/api/mcp/reload", { method: "POST" });
        if (!rl.ok) {
          const e = ((await rl.json()) || {}).error;
          setStatusText("已写入项目 .doge/mcp.json，但重新加载失败：" + (e || "未知错误"), true);
          btn.disabled = false;
          return;
        }
        setStatusText("已导入并重新加载 MCP 配置");
        break;
      }
      default:
        return;
    }
  } catch (err) {
    setStatusText("✗ " + String(err.message || err), true);
    btn.disabled = false;
    return;
  }
  openMcp(); // refresh the whole panel after any successful action
}

// applySessionMcp lands a pending per-session toggle via POST /api/reload
// (the same manual reload as models/auth/permissions).
async function applySessionMcp() {
  const r = await api("/api/reload", { method: "POST" });
  if (!r.ok) throw new Error("重载失败");
  const res = await r.json().catch(() => ({}));
  setStatusText(res.mcpApplied ? "已重载，本会话 MCP 状态已生效" : "已重载配置");
}

function renderMcpModal(body, srv, sess) {
  body.textContent = "";

  // 本会话：per-session enable/disable（remote 会话不可单独配置）。
  const sessSec = document.createElement("div");
  sessSec.className = "mesh-section";
  const sessTitle = document.createElement("div");
  sessTitle.className = "mesh-section-title";
  sessTitle.textContent = "本会话";
  sessSec.appendChild(sessTitle);

  if (!sess || !sess.available) {
    const p = document.createElement("div");
    p.className = "mesh-muted";
    p.textContent = "本进程没有注入 MCP 工具组（未配置 mcpServers 或 --no-mcp）。";
    sessSec.appendChild(p);
  } else if (sess.kind === "remote") {
    const p = document.createElement("div");
    p.className = "mesh-muted";
    p.textContent = "远端派发任务的会话不单独配置 MCP（由派发节点的策略决定）。";
    sessSec.appendChild(p);
  } else {
    const row = document.createElement("div");
    row.className = "mcp-session-row";
    const label = document.createElement("span");
    label.textContent = "MCP 工具（mcp 代理 + direct 提升工具）";
    row.appendChild(label);
    const badge = document.createElement("span");
    badge.className = "mesh-badge " + (sess.enabled ? "ok" : "no");
    badge.textContent = sess.enabled ? "启用" : "停用";
    row.appendChild(badge);
    if (sess.pending) {
      const pendingBadge = document.createElement("span");
      pendingBadge.className = "mesh-badge warn";
      pendingBadge.textContent = "待重载生效";
      row.appendChild(pendingBadge);
      const apply = document.createElement("button");
      apply.textContent = "应用（重载）";
      apply.title = "立即重载配置使本次启停生效";
      apply.dataset.mcpAction = "session-apply";
      row.appendChild(apply);
    }
    const toggle = document.createElement("button");
    toggle.textContent = sess.enabled ? "停用" : "启用";
    toggle.dataset.mcpAction = "session-toggle";
    toggle.dataset.value = sess.enabled ? "off" : "on";
    row.appendChild(toggle);
    sessSec.appendChild(row);
  }
  body.appendChild(sessSec);

  // 全局操作行。
  const ops = document.createElement("div");
  ops.className = "mcp-ops";
  const reloadBtn = document.createElement("button");
  reloadBtn.textContent = "↻ 重新加载 MCP 配置";
  reloadBtn.title = "重读 mcp.json/.mcp.json 并重建连接（配置修改后点这里生效）";
  reloadBtn.dataset.mcpAction = "config-reload";
  ops.appendChild(reloadBtn);
  body.appendChild(ops);

  // 服务器列表。
  const servers = (srv && srv.servers) || [];
  const sec = document.createElement("div");
  sec.className = "mesh-section";
  const sh = document.createElement("div");
  sh.className = "mesh-section-title";
  sh.textContent = servers.length ? "服务器 " + servers.length + " 个" : "未配置任何 MCP 服务器";
  sec.appendChild(sh);
  for (const s of servers) sec.appendChild(mcpServerCard(s));
  body.appendChild(sec);

  // 添加服务器表单（写入项目 .doge/mcp.json；重新加载后生效）。
  body.appendChild(mcpAddForm());
}

function mcpServerCard(s) {
  const card = document.createElement("div");
  card.className = "mesh-node";
  const head = document.createElement("div");
  head.className = "mesh-node-head";
  const name = document.createElement("span");
  name.className = "mesh-node-name";
  name.textContent = s.name;
  head.appendChild(name);
  const transport = document.createElement("span");
  transport.className = "mesh-muted";
  transport.textContent = s.transport === "http" ? "http" : "stdio";
  head.appendChild(transport);
  card.appendChild(head);

  const meta = document.createElement("div");
  meta.className = "mesh-node-meta";
  const st = document.createElement("span");
  if (!s.enabled) {
    st.className = "mesh-badge no";
    st.textContent = "已禁用";
  } else if (s.connected) {
    st.className = "mesh-badge ok";
    st.textContent = "已连接";
  } else {
    st.className = "mesh-badge";
    st.textContent = s.cache ? "未连接（缓存）" : "未连接";
  }
  meta.appendChild(st);
  const tools = s.tools || [];
  const count = document.createElement("span");
  count.className = "mesh-muted";
  count.textContent = "工具 " + tools.length;
  meta.appendChild(count);
  if (s.direct) {
    const d = document.createElement("span");
    d.className = "mesh-badge run";
    d.title = "工具提升为一等工具（server__tool 直接出现在模型工具列表）";
    d.textContent = "一等";
    meta.appendChild(d);
  }
  if (s.autoStart) {
    const a = document.createElement("span");
    a.className = "mesh-badge run";
    a.title = "发现/重载后自动启动并连接";
    a.textContent = "自启";
    meta.appendChild(a);
  }
  if (s.error) {
    const err = document.createElement("span");
    err.className = "mesh-muted";
    err.title = s.error;
    err.textContent = "错误: " + (s.error.length > 40 ? s.error.slice(0, 40) + "…" : s.error);
    meta.appendChild(err);
  }
  card.appendChild(meta);

  // 工具清单默认折叠，点击头部展开/收起。
  if (tools.length) {
    const list = document.createElement("div");
    list.className = "mcp-tools hidden";
    for (const t of tools) {
      const line = document.createElement("div");
      line.className = "mcp-tool-line";
      line.textContent = (s.name + "__" + t.name) + (t.description ? "  — " + t.description : "");
      list.appendChild(line);
    }
    head.style.cursor = "pointer";
    head.addEventListener("click", () => list.classList.toggle("hidden"));
    card.appendChild(list);
  }

  // 操作按钮。
  const actions = document.createElement("div");
  actions.className = "mcp-actions";
  const mkBtn = (text, act, title, extra) => {
    const b = document.createElement("button");
    b.textContent = text;
    b.dataset.mcpAction = act;
    b.dataset.server = s.name;
    if (title) b.title = title;
    Object.assign(b, extra || {});
    return b;
  };
  actions.appendChild(mkBtn("重连", "server-reconnect", "断开并重连该服务器，刷新工具缓存"));
  // 一等提升 / 自启切换：写项目 .doge/mcp.json，即时生效
  if (s.direct) {
    actions.appendChild(mkBtn("改回代理", "server-direct-off", "取消一等提升：工具改由 mcp 代理按需 search→call"));
  } else {
    actions.appendChild(mkBtn("设为一等", "server-direct-on", "把全部工具提升为一等工具（server__tool），注意会增加上下文占用"));
  }
  if (s.autoStart) {
    actions.appendChild(mkBtn("关闭自启", "server-autostart-off", "不再随发现/重载自动连接（改为懒连接）"));
  } else {
    actions.appendChild(mkBtn("自启", "server-autostart-on", "发现/重载后自动启动并连接"));
  }
  if (s.enabled) {
    actions.appendChild(mkBtn("禁用", "server-disable", "写 disabled 到项目 .doge/mcp.json（重新加载 MCP 配置后生效）"));
  } else {
    actions.appendChild(mkBtn("启用", "server-enable", "清除 disabled 标记（重新加载 MCP 配置后生效）"));
  }
  actions.appendChild(mkBtn("删除", "server-remove", "从项目 .doge/mcp.json 移除该定义"));
  card.appendChild(actions);
  return card;
}

function mcpAddForm() {
  const form = document.createElement("div");
  form.className = "mesh-section mcp-add";
  const title = document.createElement("div");
  title.className = "mesh-section-title";
  title.textContent = "导入配置（写入项目 .doge/mcp.json，重新加载后生效）";
  form.appendChild(title);

  const ta = document.createElement("textarea");
  ta.id = "mcp-import-json";
  ta.rows = 7;
  ta.spellcheck = false;
  // 预填社区标准格式示例，直接改名字/命令即可用
  ta.value = JSON.stringify(
    {
      "my-mcp-server": {
        type: "stdio",
        command: "npx",
        args: ["-y", "some-mcp-server"],
      },
    },
    null,
    2
  );
  form.appendChild(ta);

  const importBtn = document.createElement("button");
  importBtn.className = "primary";
  importBtn.textContent = "导入";
  importBtn.title = "同名 server 做字段合并；支持 stdio（type+command+args）与 http（type+url）";
  importBtn.dataset.mcpAction = "config-import";
  form.appendChild(importBtn);
  return form;
}

/* ---------------- composer 浮层：模型选择 / 思考级别 ---------------- */
// 浮层为 body 直挂的绝对定位菜单，点击别处即关（document click 统一收口）
function closePopovers() {
  document.querySelectorAll(".menu-pop").forEach((el) => el.remove());
}

// anchorPop 在锚点元素上方弹出菜单（composer 贴底，向上展开）。
// 内容填充后必须再调 positionPop，否则按空容器高度定位会被视口底部裁掉。
function anchorPop(anchor, className) {
  closePopovers();
  closeSelects();
  const pop = document.createElement("div");
  pop.className = "menu-pop" + (className ? " " + className : "");
  document.body.appendChild(pop);
  positionPop(pop, anchor);
  return pop;
}

// positionPop 依据浮层实际尺寸重新定位：优先锚点上方，放不下落下方
function positionPop(pop, anchor) {
  const r = anchor.getBoundingClientRect();
  const h = pop.offsetHeight, w = pop.offsetWidth;
  let top = r.top - h - 8;
  if (top < 8) top = Math.min(r.bottom + 8, window.innerHeight - h - 8);
  pop.style.top = Math.max(8, top) + "px";
  pop.style.left = Math.min(Math.max(8, r.right - w), window.innerWidth - w - 8) + "px";
}

// currentModelInfo 当前模型条目（spec 匹配 /api/models 列表）
function currentModelInfo() {
  return state.models.find((m) => m.spec === state.modelSpec) || null;
}

// thinkingLabel 把后端级别映射为中文档位（minimal/low→低，medium→中…）
function thinkingLabel(level) {
  return { off: "关", minimal: "极低", low: "低", medium: "中", high: "高", xhigh: "最高", max: "最高" }[level] || level || "最高";
}

function updateThinkingBtn() {
  const text = "⊕ " + thinkingLabel(state.thinking) + " ▾";
  $("#thinking-btn").textContent = text;
  $("#nt-thinking").textContent = text;
}

function updateModelBtn() {
  const spec = state.modelSpec || "";
  const text = "◇ " + (spec ? spec.split("/").pop() : "模型") + " ▾";
  $("#model-btn").textContent = text;
  $("#nt-model").textContent = text;
}

// thinkingMenuOpts 思考级别菜单配置：模型声明了档位（thinkingLevels）时按声明
// 生成，否则沿用内置 low/medium/high/xhigh；当前档位每次展开前重读
function thinkingMenuOpts() {
  return {
    getOptions: () => {
      const model = currentModelInfo();
      const label = { off: "关", minimal: "极低", low: "低", medium: "中", high: "高", xhigh: "最高", max: "最高" };
      const declared = model && Array.isArray(model.thinkingLevels) ? model.thinkingLevels : [];
      const levels = declared.length ? declared : ["low", "medium", "high", "xhigh"];
      // 关固定在首位：档位关闭由适配器兜底（anthropic budget=0、responses 不带字段）
      return [["off", "关"], ...levels.filter((l) => l !== "off").map((l) => [l, label[l] || l])];
    },
    // max 与 xhigh 同为"最高"档：settings 里默认级别可能是 max
    getValue: () => (state.thinking === "max" ? "xhigh" : state.thinking || "xhigh"),
    searchable: false,
    align: "right",
    onOpen: closePopovers,
    onChange: (v) => setThinkingLevel(v),
  };
}

function setThinkingLevel(level) {
  api("/api/thinking", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ level }),
  })
    .then((r) => {
      if (!r.ok) throw new Error("set thinking level failed");
      state.thinking = level;
      updateThinkingBtn();
      setStatusText("思考级别：" + thinkingLabel(level));
    })
    .catch(() => setStatusText("思考级别设置失败", true));
}

// modelMenuOpts 模型菜单配置：按 provider 分组，底部挂顾问入口（只读展示；
// 配置在 设置 → 顾问）
function modelMenuOpts() {
  return {
    // 按 provider 分组，组头小字；自定义模型与内置模型自然分区
    getOptions: () =>
      state.models.map((m) => {
        const badges = [];
        if ((m.input || []).includes("image")) badges.push("视觉");
        if (m.reasoning) badges.push("推理");
        if (m.contextWindow >= 1e6) badges.push("1M");
        // 兜底追加的当前模型实际不可用（无密钥）：标注而非误导"有模型"
        if (m.available === false) badges.push("未配置密钥");
        return { value: m.spec, label: m.id, group: m.provider, badges };
      }),
    getValue: () => state.modelSpec || "",
    emptyText: "未加载模型列表",
    popClass: "model-menu",
    align: "right",
    onOpen: closePopovers,
    onChange: (v) => switchModel(v),
    renderFooter: (foot, { close }) => {
      const adv = state.advisorView;
      const head = document.createElement("div");
      head.className = "ui-select-group";
      head.textContent = "顾问";
      foot.appendChild(head);
      const item = document.createElement("button");
      item.type = "button";
      item.className = "menu-item advisor-menu-row";
      const label = document.createElement("span");
      if (adv && adv.enabled) {
        label.textContent = (adv.mode === "periodic" ? "定期审阅中" : "按需咨询中") + " · 点此配置";
        item.title = "顾问用量独立统计，可在 设置 → 顾问 查看；开启即把完整对话发给顾问模型供应商计费";
      } else {
        label.textContent = "未启用 · 点此开启";
        item.title = "第二模型把关：按需咨询或定期审阅；会把完整对话发给顾问模型供应商计费";
      }
      item.appendChild(label);
      item.addEventListener("click", (e) => {
        e.stopPropagation();
        close();
        openSettings("advisor");
      });
      foot.appendChild(item);
    },
  };
}

function menuBadge(text) {
  const b = document.createElement("span");
  b.className = "menu-badge";
  b.textContent = text;
  return b;
}

function switchModel(spec) {
  api("/api/model", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ spec }),
  })
    .then((r) => {
      if (!r.ok) throw new Error("switch model failed");
      state.modelSpec = spec;
      updateModelBtn();
      setStatusText("模型：" + spec);
    })
    .catch(() => setStatusText("模型切换失败", true));
}

/* ---------------- ＋菜单（附件/技能）与项目目录 picker ---------------- */
function openAddMenu(anchor) {
  const pop = anchorPop(anchor);
  const attach = document.createElement("button");
  attach.className = "menu-item";
  attach.textContent = "📎 附件";
  attach.title = "选择文件或图片（也可直接拖拽/粘贴到输入框）";
  attach.addEventListener("click", () => {
    closePopovers();
    $("#file-input").click();
  });
  pop.appendChild(attach);

  positionPop(pop, anchor);
  const head = document.createElement("div");
  head.className = "menu-head";
  head.textContent = "技能";
  pop.appendChild(head);
  const box = document.createElement("div");
  box.className = "menu-note";
  box.textContent = "加载中…";
  pop.appendChild(box);
  api("/api/skills", { credentials: "same-origin" })
    .then((r) => r.json())
    .then((j) => {
      box.remove();
      const skills = (j.skills || []).filter((s) => !s.disabled);
      if (!skills.length) {
        const none = document.createElement("div");
        none.className = "menu-note";
        none.textContent = "暂无可用技能";
        pop.appendChild(none);
        return;
      }
      for (const sk of skills) {
        const item = document.createElement("button");
        item.className = "menu-item";
        item.title = sk.description || sk.name;
        const name = document.createElement("span");
        name.className = "t-name";
        name.textContent = "✦ " + sk.name;
        item.appendChild(name);
        const desc = document.createElement("span");
        desc.className = "t-arg";
        desc.textContent = sk.description || "";
        item.appendChild(desc);
        item.addEventListener("click", () => {
          closePopovers();
          const input = $("#input");
          input.value = (input.value ? input.value + " " : "") + "/skill:" + sk.name + " ";
          input.focus();
        });
        pop.appendChild(item);
      }
    })
    .then(() => positionPop(pop, anchor))
    .catch(() => {
      box.textContent = "技能加载失败";
    });
}

function newSessionIn(cwd) {
  api("/api/session/new", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ cwd }),
  })
    .then((r) => {
      if (!r.ok) throw new Error((r.status === 409 ? "运行中，请先中断" : "新建会话失败"));
      setStatusText("已在新目录打开会话：" + cwd);
    })
    .catch((e) => setStatusText(String(e.message || e), true));
}

/* ---------------- 新建会话窗口 ---------------- */
function greeting() {
  const h = new Date().getHours();
  if (h < 6) return "夜深了，还在奋斗呀";
  if (h < 12) return "早上好呀";
  if (h < 14) return "中午好呀";
  if (h < 18) return "下午好呀";
  return "晚上好呀，今天辛苦啦";
}

function projectLabel(cwd) {
  return cwd ? cwd.split("/").filter(Boolean).pop() : "全局目录";
}

function openNewTask() {
  state.ntCwd = state.cwd || state.globalCwd || "";
  $("#newtask-greet").textContent = greeting();
  $("#nt-project-name").textContent = projectLabel(state.ntCwd);
  $("#nt-input").value = "";
  $("#newtask").classList.remove("hidden");
  bindNewTask();
  $("#nt-input").focus();
}

let ntBound = false;
function bindNewTask() {
  if (ntBound) return;
  ntBound = true;
  $("#nt-project").addEventListener("click", (e) => {
    e.stopPropagation();
    openProjectMenu(e.currentTarget);
  });
  attachMenu($("#nt-model"), modelMenuOpts());
  attachMenu($("#nt-thinking"), thinkingMenuOpts());
  $("#nt-send").addEventListener("click", submitNewTask);
  $("#nt-input").addEventListener("keydown", (e) => {
    if (e.key === "Enter" && !e.shiftKey && !e.isComposing && e.keyCode !== 229) {
      e.preventDefault();
      submitNewTask();
    }
    if (e.key === "Escape") $("#newtask").classList.add("hidden");
  });
  $("#newtask").addEventListener("click", (e) => {
    if (e.target === $("#newtask")) $("#newtask").classList.add("hidden");
  });
}

// openProjectMenu 新建窗口里的项目下拉：当前/全局/最近项目
function openProjectMenu(anchor) {
  const pop = anchorPop(anchor);
  const set = (cwd) => {
    state.ntCwd = cwd;
    $("#nt-project-name").textContent = projectLabel(cwd);
    closePopovers();
  };
  const opts = [];
  if (state.cwd) opts.push({ cwd: state.cwd, label: "当前项目 · " + projectLabel(state.cwd) });
  if (state.globalCwd && state.globalCwd !== state.cwd) {
    opts.push({ cwd: state.globalCwd, label: "全局目录 · " + projectLabel(state.globalCwd) });
  }
  const seen = new Set(opts.map((o) => o.cwd));
  for (const o of opts) {
    const item = document.createElement("button");
    item.className = "menu-item" + (o.cwd === state.ntCwd ? " current" : "");
    const name = document.createElement("span");
    name.className = "t-name";
    name.textContent = "📁 " + o.label;
    item.appendChild(name);
    const arg = document.createElement("span");
    arg.className = "t-arg";
    arg.textContent = o.cwd;
    item.appendChild(arg);
    item.addEventListener("click", (e) => {
      e.stopPropagation();
      set(o.cwd);
    });
    pop.appendChild(item);
  }
  // 目录浏览器：由 /api/fs/ls 提供数据，逐级进入后"选择此目录"
  const browseHead = document.createElement("div");
  browseHead.className = "menu-head";
  browseHead.textContent = "浏览目录";
  pop.appendChild(browseHead);
  const browse = document.createElement("div");
  browse.className = "menu-browse";
  browse.textContent = "加载中…";
  pop.appendChild(browse);
  const loadBrowse = (p) => {
    browse.textContent = "加载中…";
    api("/api/fs/ls?path=" + encodeURIComponent(p || ""), { credentials: "same-origin" })
      .then((r) => r.json())
      .then((j) => {
        browse.textContent = "";
        const cur = document.createElement("button");
        cur.className = "menu-item browse-pick";
        const cn = document.createElement("span");
        cn.className = "t-name";
        cn.textContent = "✓ 选择此目录";
        cur.appendChild(cn);
        const cp = document.createElement("span");
        cp.className = "t-arg";
        cp.textContent = j.path;
        cur.appendChild(cp);
        cur.addEventListener("click", (e) => {
          e.stopPropagation();
          set(j.path);
        });
        browse.appendChild(cur);
        if (j.parent) {
          const up = document.createElement("button");
          up.className = "menu-item";
          const un = document.createElement("span");
          un.className = "t-name";
          un.textContent = "⌃ 上一级";
          up.appendChild(un);
          up.addEventListener("click", (e) => {
            e.stopPropagation();
            loadBrowse(j.parent);
          });
          browse.appendChild(up);
        }
        for (const d of j.dirs || []) {
          const item = document.createElement("button");
          item.className = "menu-item";
          const nm = document.createElement("span");
          nm.className = "t-name";
          nm.textContent = d.name;
          item.appendChild(nm);
          item.addEventListener("click", (e) => {
            e.stopPropagation();
            loadBrowse(d.path);
          });
          browse.appendChild(item);
        }
        browse.scrollTop = 0;
      })
      .catch(() => {
        browse.textContent = "目录加载失败";
      });
  };
  loadBrowse(state.globalCwd || state.cwd || "");

  api("/api/sessions", { credentials: "same-origin" })
    .then((r) => r.json())
    .then((j) => {
      for (const s of j.sessions || []) {
        const cwd = s.cwd || "";
        if (!cwd || seen.has(cwd)) continue;
        seen.add(cwd);
        const item = document.createElement("button");
        item.className = "menu-item";
        const name = document.createElement("span");
        name.className = "t-name";
        name.textContent = "📁 " + projectLabel(cwd);
        item.appendChild(name);
        const arg = document.createElement("span");
        arg.className = "t-arg";
        arg.textContent = cwd;
        item.appendChild(arg);
        item.addEventListener("click", (e) => {
          e.stopPropagation();
          set(cwd);
        });
        pop.appendChild(item);
      }
      positionPop(pop, anchor);
    })
    .catch(() => {});
  positionPop(pop, anchor);
}

// newtask 关闭

function submitNewTask() {
  const text = $("#nt-input").value.trim();
  if (!text) return;
  const cwd = state.ntCwd || state.globalCwd || "";
  $("#nt-send").disabled = true;
  api("/api/session/new", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ cwd }),
  })
    .then((r) => {
      if (!r.ok) throw new Error("新建会话失败");
      return api("/api/prompt", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ text }),
      });
    })
    .then((r) => {
      if (!r.ok) throw new Error("发送失败");
      $("#newtask").classList.add("hidden");
      $("#nt-send").disabled = false;
    })
    .catch((e) => {
      setStatusText(String(e.message || e), true);
      $("#nt-send").disabled = false;
    });
}

/* ---------------- REST loads ---------------- */
function loadModels() {
  api("/api/models", { credentials: "same-origin" })
    .then((r) => r.json())
    .then((j) => {
      state.models = j.models || [];
      updateModelBtn();
    })
    .catch(() => {});
}

function loadSession() {
  // Loading affordance while the transcript is fetched and rendered: big
  // sessions (remote-task forks especially) take a moment to transfer.
  $("#messages").classList.add("pane-loading");
  if (caps.desktop) setStatusText("正在加载会话…");
  return api("/api/session", { credentials: "same-origin" })
    .then((r) => r.json())
    .then((info) => {
      state.messages = info.messages || [];
      if (caps.paging) {
        state.msgOffset = info.earlierCount || 0;
        // userOffset：加载窗口之前的用户消息数（服务端按全量转录计数）；缺席回退 0
        state.userOffset = typeof info.userOffset === "number" ? info.userOffset : 0;
      }
      state.sessionKind = info.kind || "";
      state.sessionSourceName = info.sourceName || "";
      state.sessionSourcePeer = info.sourcePeerId || "";
      renderAll();
      clearSwitching(); // 会话加载完成，切换守卫即使 session_reset 丢失也能解除
    })
    .catch((e) => {
      // 桌面端给粘性提示；web 静默（5s 轮询与重连自愈）
      if (caps.desktop) setStatusText("加载会话失败：" + String((e && e.message) || e), true);
    })
    .finally(() => {
      $("#messages").classList.remove("pane-loading");
      if (caps.desktop && !sbSticky) setStatusText(""); // 加载失败时保留粘性错误
    });
}

function fetchStatus() {
  api("/api/status", { credentials: "same-origin" })
    .then((r) => {
      if (r.status === 401) location.reload(); // 凭据失效：回登录页
      return r;
    })
    .then((r) => r.json())
    .then((st) => {
      state.sessionId = st.sessionId || "";
      state.cwd = st.cwd || "";
      state.globalCwd = st.globalCwd || "";
      state.advisorView = st.advisor || null;
      // 设置页顾问用量随状态轮询刷新（打开期间咨询次数/缓存值要能实时看到）
      const advBox = document.querySelector(".advisor-stats");
      if (advBox) fillAdvisorStats(advBox, state.advisorView);
      if (st.model) {
        state.modelSpec = st.model;
        updateModelBtn();
      }
      if (st.thinking) {
        state.thinking = st.thinking;
        updateThinkingBtn();
      }
      setBusy(st.streaming);
      setReadOnly(st.writable === false);
      // 粘性错误提示不被周期轮询覆盖（接管按钮仍常驻侧栏可点）
      if (sbSticky) return;
      if (st.writable === false) {
        setStatusText(st.owner ? "会话正被「" + st.owner + "」使用（只读）" : "会话正被其他窗口使用（只读）");
      } else {
        const want = st.streaming ? "运行中…" : (st.errorMessage ? "错误: " + st.errorMessage : "就绪");
        // 常态「就绪」在操作反馈保留期内不覆盖；错误/运行中是状态变化，立即显示
        if (want === "就绪" && Date.now() < sbHoldUntil) return;
        $("#sb-status-text").textContent = want;
        sbHoldUntil = 0;
      }
    })
    .catch(() => {});
}

/* ---------------- websocket ---------------- */
// connectWS 建立 console 事件流：传输差异在平台适配层（web: 真 WebSocket +
// 指数退避重连；desktop: wails Events + 快照续接），onFrame 收已解析帧。
function connectWS() {
  connect(
    (frame) => handleEvent(frame),
    (online) => {
      state.connected = online;
      $("#conn-dot").className = "status-dot " + (online ? "on" : "off");
      if (!online) return;
      state.retry = 0;
      // 断线期间保留的权限/提问弹窗重挂（此后应答仍优先走 socket，失败落 REST）
      if (state.permAsk) showPermAsk(state.permAsk);
      if (state.question) showQuestion({ question: state.question });
      // 重连即视图重建，切换守卫不再等可能丢失的 session_reset
      clearSwitching();
    }
  );
}

/* ---------------- event handling ---------------- */
let streamTimer = null;
function scheduleStreamRender() {
  if (streamTimer) return;
  streamTimer = requestAnimationFrame(() => {
    streamTimer = null;
    renderStreaming();
  });
}

function handleEvent(m) {
  switch (m.type) {
    case "session_info": {
      // 快照即视图重建：切换守卫不再等可能丢失的 session_reset
      clearSwitching();
      state.messages = m.messages || [];
      if (caps.paging) {
        state.msgOffset = m.earlierCount || 0;
        // 快照携带 userOffset（窗口之前的用户消息数）则采用，缺席保留现值
        if (typeof m.userOffset === "number") state.userOffset = m.userOffset;
      }
      state.streaming = m.streaming ? (m.streamingMessage || { role: "assistant", content: [] }) : null;
      if (m.sessionId) state.sessionId = m.sessionId;
      setBusy(!!m.streaming);
      renderAll();
      // 重连快照若携带仍未应答的权限/提问则恢复弹窗（渐进增强字段，缺席不动）
      if (Array.isArray(m.pendingAsks) && m.pendingAsks.length) showPermAsk(m.pendingAsks[m.pendingAsks.length - 1]);
      if (Array.isArray(m.pendingQuestions) && m.pendingQuestions.length) showQuestion(m.pendingQuestions[m.pendingQuestions.length - 1]);
      if (m.model) {
        state.modelSpec = m.model;
        updateModelBtn();
      }
      break;
    }
    case "agent_start":
    case "turn_start":
      if (m.type === "agent_start") clearToolChips();
      setBusy(true);
      setStatusText("运行中…");
      break;
    case "message_start":
      state.streaming = { role: m.message.role, content: m.message.content || [] };
      renderStreaming();
      break;
    case "message_update":
      state.streaming = m.message || state.streaming;
      scheduleStreamRender();
      break;
    case "message_end": {
      const msg = m.message;
      if (msg) {
        if (msg.role === "assistant" || msg.role === "user" || msg.role === "toolResult") {
          state.messages.push(msg);
          appendMessageDOM(msg);
        }
        // The committed tool result replaces its live execution card in-flow.
        if (msg.role === "toolResult" && msg.toolCallId) {
          removeChip(msg.toolCallId);
        }
      }
      clearStreaming();
      break;
    }
    case "tool_execution_start":
      addToolChip(m.toolCallId, m.toolName, m.args || {}, "running");
      break;
    case "tool_execution_update":
      updateToolChip(m.toolCallId, m.partialResult, "running");
      break;
    case "tool_execution_end":
      updateToolChip(m.toolCallId, m.result, m.isError ? "error" : "done");
      break;
    case "turn_end":
      break;
    case "agent_end":
      // The committed transcript now carries the tool calls and results;
      // the transient live chips are no longer needed.
      clearToolChips();
      setBusy(false);
      setStatusText("完成");
      fetchStatus();
      // A lazily created session file materializes with the first message;
      // refresh the sidebar so it shows up.
      populateSessions();
      break;
    case "permission_ask":
      showPermAsk(m);
      break;
    case "question":
      showQuestion(m);
      break;
    case "mesh_progress":
      if (m.meshProgress && m.meshProgress.message) {
        setStatusText("远端任务 " + (m.meshProgress.taskId || "") + ": " + m.meshProgress.message);
      }
      break;
    case "session_reset":
      // A session /new or switch happened (here or in another tab); reload.
      resetWebConversation();
      break;
    case "session_list_changed":
      // A session was deleted somewhere; refresh the sidebar.
      populateSessions();
      break;
    case "session_control":
      // Ownership changed (someone released or force-took the session);
      // re-fetch status so this window's read-only state stays current.
      fetchStatus();
      break;
    default:
      break;
  }
}

function clearStreaming() {
  if (state.streamingEl) {
    state.streamingEl.remove();
    state.streamingEl = null;
  }
  state.streaming = null;
}

function setBusy(busy) {
  state.busy = busy;
  $("#input").disabled = busy;
  $("#send-btn").disabled = busy;
  $("#attach-btn").disabled = busy;
  $("#abort-btn").classList.toggle("hidden", !busy);
}

let sbHoldUntil = 0; // 操作反馈保留截止（见 setStatusText）
let sbSticky = false; // 当前是粘性错误提示：不被 5s 轮询覆盖，直到下一次非粘性提示
function setStatusText(t, sticky) {
  const el = $("#sb-status-text");
  el.textContent = sticky ? "⚠ " + t : t;
  el.classList.toggle("error", !!sticky);
  // 粘性错误（发送/接管/保存失败等）持续显示；任何常规提示（发送成功、切会话、
  // 接管成功…）都会解除粘性。普通反馈仍保留 4s：5s 轮询的「就绪」不覆盖。
  sbSticky = !!sticky && !!t;
  sbHoldUntil = Date.now() + 4000;
}

/* ---------------- rendering ---------------- */

// The live region (#live) holds the streaming message and the live tool
// activity strip, and is always kept AFTER all committed messages. Without
// it, committed messages appended to #messages end up below the tool strip,
// making in-progress content render mid-conversation and then "jump" to the
// bottom once committed.
function ensureLive() {
  const host = $("#messages");
  let live = $("#live");
  if (!live) {
    live = document.createElement("div");
    live.id = "live";
    host.appendChild(live);
  }
  return { live };
}

// buildTurns 把平铺消息切成回合：一条 user 消息开启一个回合，其后所有
// 非用户消息（思考/工具/中间输出/用量）都归属该回合，直到下一条 user。
function buildTurns(messages) {
  const turns = [];
  let cur = null;
  for (const m of messages) {
    if (m.role === "user" || !cur) {
      cur = { user: m.role === "user" ? m : null, rest: m.role === "user" ? [] : [m] };
      turns.push(cur);
    } else {
      cur.rest.push(m);
    }
  }
  return turns;
}

// turnDuration 回合耗时文案：最后一条消息与用户消息的时间差
function turnDuration(turn) {
  const start = turn.user ? turn.user.timestamp || 0 : 0;
  let end = start;
  for (const m of turn.rest) {
    if (m.timestamp && m.timestamp > end) end = m.timestamp;
  }
  const sec = Math.max(0, Math.round((end - start) / 1000));
  if (sec < 60) return sec + " 秒";
  return Math.floor(sec / 60) + " 分 " + (sec % 60) + " 秒";
}

// 回合的最后一条带正文的助手消息：折叠时唯一留在折叠区外的"最终输出"
function finalAssistantIdx(rest) {
  for (let i = rest.length - 1; i >= 0; i--) {
    const m = rest[i];
    if (m.role !== "assistant") continue;
    const blocks = normalizeContent(m.content);
    if (blocks.some((b) => b.type === "text" && (b.text || "").trim())) return i;
  }
  return -1;
}

// renderTurn 渲染一个回合：完成的回合把中间过程折叠进"已工作 N"行
// （token 用量只在展开后可见），最终输出留在外面；流式中的回合全程展开。
// 注意最后一条助手消息常是"思考+工具+正文"混合体：按块拆分，正文留在外面，
// 过程块（含该条消息的用量）进折叠。
function renderTurn(turn, live) {
  const frag = document.createDocumentFragment();
  if (turn.user) {
    const un = renderMessage(turn.user, state.messages);
    frag.appendChild(un);
    state.msgEls.set(turn.user, un);
  }
  const fi = finalAssistantIdx(turn.rest);
  const intermediates = [];
  let final = null;
  turn.rest.forEach((m, i) => {
    if (i === fi && m.role === "assistant") {
      const blocks = normalizeContent(m.content);
      const textBlocks = blocks.filter((b) => b.type === "text" && (b.text || "").trim());
      const procBlocks = blocks.filter((b) => !(b.type === "text" && (b.text || "").trim()));
      if (procBlocks.length) intermediates.push({ ...m, content: procBlocks });
      final = { ...m, content: textBlocks };
    } else {
      intermediates.push(m);
    }
  });
  const collapsed = !!final && !live;

  const renderOne = (m) => {
    if (m.role === "toolResult") return null;
    const node = renderMessage(m, state.messages);
    state.msgEls.set(m, node);
    return node;
  };

  if (collapsed) {
    const fold = document.createElement("details");
    fold.className = "fold turn-fold";
    const sum = document.createElement("summary");
    const name = document.createElement("span");
    name.className = "t-name";
    name.textContent = "已工作 " + turnDuration(turn);
    sum.appendChild(name);
    fold.appendChild(sum);
    const box = document.createElement("div");
    box.className = "turn-box";
    for (const m of intermediates) {
      const node = renderOne(m);
      if (node) box.appendChild(node);
    }
    fold.appendChild(box);
    frag.appendChild(fold);
  } else {
    for (const m of intermediates) {
      const node = renderOne(m);
      if (node) frag.appendChild(node);
    }
  }
  if (final) {
    const node = renderMessage(final, state.messages, true);
    state.msgEls.set(final, node);
    frag.appendChild(node);
  }
  return frag;
}

function renderAll() {
  const host = $("#messages");
  // Preserve the reading position across a rebuild: stick to the bottom if
  // the user was there, otherwise keep the same distance from the bottom.
  const stick = nearBottom(host);
  const dist = host.scrollHeight - host.scrollTop - host.clientHeight;
  host.textContent = "";
  state.msgEls = new Map();
  if (caps.paging && state.msgOffset > 0) {
    const earlierBtn = document.createElement("button");
    earlierBtn.className = "earlier-btn";
    earlierBtn.textContent = "↑ 加载更早（" + state.msgOffset + " 条）";
    earlierBtn.addEventListener("click", loadEarlier);
    host.appendChild(earlierBtn);
  }
  const turns = buildTurns(state.messages);
  turns.forEach((turn, i) => {
    const isLast = i === turns.length - 1;
    host.appendChild(renderTurn(turn, isLast && state.busy));
  });
  ensureLive();
  remountLiveCards();
  host.scrollTop = stick
    ? host.scrollHeight
    : Math.max(0, host.scrollHeight - dist - host.clientHeight);
}

// remountLiveCards 全量重渲后把仍在跑的实时内容挂回新 DOM：renderAll 清空了
// #messages，streamingEl/芯片引用的旧节点已脱离文档（不处理则直播输出消失）。
// 芯片清空注册表后按最近状态/参数重挂（含已收到的部分输出）；流式卡片重置
// 引用走 message_start 同款路径重建。
function remountLiveCards() {
  const chips = [...state.toolChips.values()];
  state.toolChips = new Map();
  for (const rec of chips) {
    addToolChip(rec.id, rec.name, rec.args, rec.status);
    const fresh = state.toolChips.get(rec.id);
    const text = rec.out ? rec.out.textContent : "";
    if (fresh && text) {
      fresh.out = document.createElement("div");
      fresh.out.className = "fold-content";
      fresh.out.textContent = text;
      fresh.chip.appendChild(fresh.out);
    }
  }
  if (state.streaming) {
    state.streamingEl = null;
    renderStreaming();
  }
}

function appendMessageDOM(msg) {
  // 回合折叠结构下增量定位太脆弱（新消息可能落进折叠区/改变最终输出），
  // 统一走全量重渲；renderAll 自带贴底/保位逻辑。
  renderAll();
}

// resultForToolCall finds the committed tool result for a tool call id.
function resultForToolCall(toolCallId, allMsgs) {
  if (!toolCallId || !allMsgs) return null;
  for (const m of allMsgs) {
    if (m.role === "toolResult" && m.toolCallId === toolCallId) return m;
  }
  return null;
}

// rerenderToolParent rebuilds the assistant card that contains a given tool
// call so its fold gains the just-arrived result.
function rerenderToolParent(toolResultMsg) {
  if (!toolResultMsg || !toolResultMsg.toolCallId) return;
  const parent = state.messages.find((m) =>
    m.role === "assistant" &&
    normalizeContent(m.content).some((b) => b.type === "toolCall" && b.id === toolResultMsg.toolCallId));
  if (!parent) return;
  const node = renderMessage(parent, state.messages);
  const old = state.msgEls.get(parent);
  if (old && old.parentNode) old.replaceWith(node);
  state.msgEls.set(parent, node);
}

// userRoleLabel returns the label shown on user message cards: for a
// remote-task session it is the dispatching node ("node-a (12D3Ko)") instead
// of "user".
function userRoleLabel() {
  if (state.sessionKind === "remote" && state.sessionSourceName) {
    let label = state.sessionSourceName;
    if (state.sessionSourcePeer) {
      label += " (" + state.sessionSourcePeer.slice(0, 6) + ")";
    }
    return label;
  }
  return "user";
}

/* Render committed messages from the server's ai.Message JSON shape. */
// remoteTaskMeta recognizes a remote-task result message: the structured
// marker (details.kind) first, then the legacy "[远端任务 …]" text prefix so
// sessions persisted before the marker existed still render as task cards.
function remoteTaskMeta(msg) {
  const d = msg.details;
  if (d && typeof d === "object" && d.kind === "remote-task") return d;
  const text = plainText(normalizeContent(msg.content || []));
  const m = /^\[远端任务 ([^\]]+) 完成\] peer=(\S+) status=(\S+)(?: session=(\S+))?/.exec(text);
  if (m) return { taskId: m[1], peer: m[2], status: m[3], session: m[4] || "" };
  return null;
}

// stripRemoteTaskHeader removes the "[远端任务 …]" first line from the body
// (the card header already shows task/peer/status).
function stripRemoteTaskHeader(text) {
  return text.replace(/^\[远端任务[^\n]*\]\n?/, "");
}

// remoteTaskStatusBadge maps a task status onto the mesh badge classes.
function remoteTaskBadgeClass(status) {
  if (status === "completed") return "ok";
  if (status === "running") return "run";
  return "no";
}

const remoteTaskStatusLabels = {
  completed: "完成", error: "错误", aborted: "已中断", timeout: "超时", recovered: "已恢复", running: "运行中",
};

/* ---------------- 顾问短评卡片 ---------------- */
// 顾问短评有两种落盘形态：在线注入的正文带 <advisor_review reason=…> 头；
// 熔断未解决意见经 RecordAdvisorReview 直接以 EntryCustomMessage 落盘（正文
// 无头，Review 元信息只在 data 里）。两种都必须识别成卡片，不能伪装用户消息
function advisorReviewDetails(msg) {
  const d = msg && msg.details;
  if (!d || typeof d !== "object") return null;
  if (d.customType === "advisor_review") return d;
  if (d.Model && d.Reason) return d;
  return null;
}

// fmtReviewDuration 把 Review.Duration（纳秒）格式化成与后端短评头一致的文本
function fmtReviewDuration(ns) {
  const ms = Math.round(ns / 1e6);
  if (ms < 1000) return ms + "ms";
  const s = ms / 1000;
  return (Number.isInteger(s) ? s.toFixed(0) : s.toFixed(1)) + "s";
}

function isAdvisorReviewMsg(msg) {
  const t = plainText(normalizeContent(msg.content || []));
  if (/^<advisor_review[\s>]/.test((t || "").trimStart())) return true;
  return !!advisorReviewDetails(msg);
}

function renderAdvisorReviewCard(msg) {
  const wrap = document.createElement("div");
  wrap.className = "msg advisor-review";
  const card = document.createElement("details");
  card.className = "advisor-review-card";
  const sum = document.createElement("summary");
  sum.className = "advisor-review-head";
  const role = document.createElement("span");
  role.className = "role";
  role.textContent = "✧ 顾问短评";
  sum.appendChild(role);
  // <advisor_review reason="periodic" loop="3" model="…" duration="…"> 头部元信息；
  // 熔断落盘无头，回落到 details 里的 Review 字段
  const t = plainText(normalizeContent(msg.content || [])) || "";
  const attrs = {};
  const meta = /^<advisor_review([^>]*)>/.exec(t.trimStart());
  if (meta) {
    for (const m of meta[1].matchAll(/(\w+)="([^"]*)"/g)) attrs[m[1]] = m[2];
  }
  const d = advisorReviewDetails(msg);
  if (d) {
    if (d.Reason) attrs.reason = attrs.reason || d.Reason;
    if (d.Model) attrs.model = attrs.model || d.Model;
    if (d.Duration > 0) attrs.duration = attrs.duration || fmtReviewDuration(d.Duration);
  }
  const bits = [];
  if (attrs.reason) bits.push({ final: "终审", periodic: "定期", guardrail: "护栏" }[attrs.reason] || attrs.reason);
  if (d && d.CircuitBroken) bits.push("熔断");
  if (attrs.model) bits.push(attrs.model);
  if (attrs.duration) bits.push(attrs.duration);
  if (bits.length > 0) {
    const metaEl = document.createElement("span");
    metaEl.className = "advisor-review-meta";
    metaEl.textContent = bits.join(" · ");
    sum.appendChild(metaEl);
  }
  card.appendChild(sum);
  const body = t.replace(/^\s*<advisor_review[^>]*>/, "").replace(/<\/advisor_review>\s*$/, "").trim();
  const pre = document.createElement("div");
  pre.className = "md advisor-review-body";
  pre.innerHTML = mdToHtml(body);
  card.appendChild(pre);
  wrap.appendChild(card);
  return wrap;
}

function renderMessage(msg, allMsgs, noUsage) {
  if (msg.role === "toolResult") return null; // handled by the paired fold
  // 顾问短评（EntryCustomMessage 回放的 user 形态）：独立卡片，不伪装用户消息
  if (msg.role === "user" && isAdvisorReviewMsg(msg)) return renderAdvisorReviewCard(msg);
  const wrap = document.createElement("div");
  wrap.className = "msg " + msg.role;

  // 远端任务结果：独立折叠卡片（任务号/节点/状态 + 输出），默认收起省空间，
  // 点击头部展开完整输出。
  const rt = msg.role === "user" ? remoteTaskMeta(msg) : null;
  if (rt) {
    const wrap = document.createElement("div");
    wrap.className = "msg remote-task";
    const card = document.createElement("details");
    card.className = "remote-task-card";
    const sum = document.createElement("summary");
    sum.className = "remote-task-head";
    const role = document.createElement("span");
    role.className = "role";
    role.textContent = "远端任务";
    sum.appendChild(role);
    const badge = document.createElement("span");
    badge.className = "mesh-badge " + remoteTaskBadgeClass(rt.status);
    badge.textContent = remoteTaskStatusLabels[rt.status] || rt.status || "完成";
    sum.appendChild(badge);
    const peer = document.createElement("span");
    peer.className = "remote-task-meta";
    peer.textContent = (sessionPeerName(rt.peer) || String(rt.peer || "").slice(0, 12)) + (rt.taskId ? " · " + String(rt.taskId).slice(0, 8) : "");
    peer.title = "peer=" + (rt.peer || "") + (rt.taskId ? " task=" + rt.taskId : "") + (rt.session ? " session=" + rt.session : "");
    sum.appendChild(peer);
    card.appendChild(sum);

    const out = stripRemoteTaskHeader(plainText(normalizeContent(msg.content || [])));
    if (out) {
      const pre = document.createElement("pre");
      pre.className = "remote-task-out" + (rt.status === "error" || rt.status === "timeout" ? " error" : "");
      pre.textContent = out;
      card.appendChild(pre);
    }
    wrap.appendChild(card);
    return wrap;
  }

  const role = document.createElement("div");
  role.className = "role";
  role.textContent = msg.role === "user" ? userRoleLabel() : msg.role;
  // 远端任务会话的用户消息（即派发进来的任务）显示来源节点，其余消息角色标签隐藏
  if (msg.role === "user" && state.sessionKind === "remote") {
    wrap.classList.add("remote-in");
  }
  wrap.appendChild(role);

  const body = document.createElement("div");
  body.className = "body";

  const blocks = normalizeContent(msg.content);
  if (msg.role === "user") {
    // 用户消息：文本气泡 + 附件（图片直显、引用行渲染为可下载文件卡片）
    const texts = [];
    for (const b of blocks) {
      if (b.type === "image" && b.data) {
        const img = document.createElement("img");
        img.src = "data:" + (b.mimeType || "image/png") + ";base64," + b.data;
        img.alt = "image";
        body.appendChild(img);
      } else if (b.type === "text" && /^\[附件 /.test(b.text || "")) {
        const card = attachmentFileCard(b.text);
        if (card) body.appendChild(card);
        else texts.push(b.text || "");
      } else if (b.type === "text") {
        texts.push(b.text || "");
      }
    }
    const text = texts.join("\n");
    if (text) {
      const p = document.createElement("div");
      p.className = "md";
      p.innerHTML = userTextHtml(text);
      body.appendChild(p);
    }
    // Edit affordance: rewrite this turn and re-run from here.
    const editBtn = document.createElement("button");
    editBtn.className = "msg-edit";
    editBtn.textContent = "✎";
    editBtn.title = "编辑此消息并重新执行";
    editBtn.addEventListener("click", () => startEditUserMessage(wrap, msg));
    wrap.appendChild(editBtn);
  } else {
    // Assistant: markdown text + collapsible thinking + tool calls. Each
    // tool call is a single card whose fold also carries its committed
    // result, so the call and the result stay paired.
    for (const b of blocks) {
      if (b.type === "text") {
        const div = document.createElement("div");
        div.className = "md";
        div.innerHTML = mdToHtml(b.text || "");
        body.appendChild(div);
      } else if (b.type === "thinking") {
        body.appendChild(makeFold(thinkingTitle(b.thinking), b.thinking || "(redacted)", false, true));
      } else if (b.type === "toolCall") {
        body.appendChild(makeToolCard(b, resultForToolCall(b.id, allMsgs)));
      } else if (b.type === "image" && b.data) {
        const img = document.createElement("img");
        img.src = "data:" + (b.mimeType || "image/png") + ";base64," + b.data;
        img.alt = "image";
        body.appendChild(img);
      }
    }
    if (msg.errorMessage) {
      const err = document.createElement("div");
      err.className = "error";
      err.textContent = "错误: " + msg.errorMessage;
      body.appendChild(err);
    }
    if (!noUsage && msg.usage && (msg.usage.input || msg.usage.output)) {
      body.appendChild(makeUsageFold(msg.usage));
    }
  }
  wrap.appendChild(body);
  return wrap;
}

// thinkingTitle 思考折叠行标题：带字数（对齐 ZCode 的"思考 · 持续了N秒"形态）
function thinkingTitle(text) {
  const n = (text || "").length;
  return "思考 · " + (n >= 1000 ? (n / 1000).toFixed(1) + "k 字" : n + " 字");
}

// makeUsageFold token 用量折叠行：摘要行显示进出 tokens，展开看缓存明细
function makeUsageFold(u) {
  const d = document.createElement("details");
  d.className = "fold usage";
  const s = document.createElement("summary");
  const name = document.createElement("span");
  name.className = "t-name";
  name.textContent = "用量";
  s.appendChild(name);
  const arg = document.createElement("span");
  arg.className = "t-arg";
  arg.textContent = "in " + fmtNum(u.input ?? 0) + " / out " + fmtNum(u.output ?? 0) + " tokens";
  s.appendChild(arg);
  d.appendChild(s);
  const c = document.createElement("div");
  c.className = "fold-content";
  c.textContent =
    "input " + (u.input ?? 0) + " · output " + (u.output ?? 0) + " · total " +
    (u.totalTokens ?? ((u.input ?? 0) + (u.output ?? 0))) +
    "\ncache read " + (u.cacheRead ?? 0) + " · cache write " + (u.cacheWrite ?? 0);
  d.appendChild(c);
  return d;
}

function makeFold(title, text, open, md) {
  // Native <details> toggling only; no CSS class overrides the open state.
  const d = document.createElement("details");
  d.className = "fold";
  if (open) d.open = true;
  const s = document.createElement("summary");
  s.textContent = title;
  const c = document.createElement("div");
  c.className = "fold-content" + (md ? " md" : "");
  if (md) c.innerHTML = mdToHtml(text || "");
  else c.textContent = text;
  d.appendChild(s);
  d.appendChild(c);
  return d;
}

// toolArgPreview 提取工具参数的单行预览：bash 取首行命令，其余取首参值
function toolArgPreview(name, args) {
  if (!args) return "";
  if ((name === "bash" || name === "sh") && typeof args.command === "string") {
    const line = args.command.trim().split("\n")[0];
    return "$ " + line;
  }
  for (const k of Object.keys(args)) {
    const v = args[k];
    if (typeof v === "string" && v.trim()) return v.trim().split("\n")[0];
    if (typeof v === "number" || typeof v === "boolean") return String(v);
  }
  return "";
}

// makeToolCard renders one tool call plus its committed result as a foldable
// card: bash shows the command as a $ line, other params as a key/value list,
// and the result (if any) under a labeled block.
function makeToolCard(call, res) {
  const d = document.createElement("details");
  d.className = "fold tool-card";
  const s = document.createElement("summary");
  const dot = document.createElement("span");
  dot.className = "tool-status " + (res ? (res.isError ? "error" : "done") : "done");
  s.appendChild(dot);
  const name = document.createElement("span");
  name.className = "t-name";
  name.textContent = call.name || "tool";
  s.appendChild(name);
  const preview = toolArgPreview(call.name, call.arguments);
  if (preview) {
    const arg = document.createElement("span");
    arg.className = "t-arg";
    arg.textContent = preview;
    s.appendChild(arg);
  }
  d.appendChild(s);

  const body = document.createElement("div");
  body.className = "fold-content tool-body";

  const args = call.arguments || {};
  if ((call.name === "bash" || call.name === "sh") && typeof args.command === "string") {
    const cmd = document.createElement("pre");
    cmd.className = "tool-cmd";
    cmd.textContent = "$ " + args.command;
    body.appendChild(cmd);
    const extra = Object.assign({}, args);
    delete extra.command;
    if (Object.keys(extra).length) appendToolParams(body, extra);
  } else {
    appendToolParams(body, args);
  }

  if (res) {
    const label = document.createElement("div");
    label.className = "tool-result-label" + (res.isError ? " error" : "");
    label.textContent = res.isError ? "错误" : "结果";
    body.appendChild(label);
    const pre = document.createElement("pre");
    pre.className = "tool-out" + (res.isError ? " error" : "");
    const out = stripAnsi(plainText(normalizeContent(res.content)));
    pre.textContent = out || "(空输出)";
    body.appendChild(pre);
  }
  d.appendChild(body);
  return d;
}

// appendToolParams renders a params object as compact key/value rows.
function appendToolParams(container, args) {
  for (const [k, v] of Object.entries(args)) {
    if (v === undefined || v === null || v === "") continue;
    const row = document.createElement("div");
    row.className = "tool-param";
    const key = document.createElement("span");
    key.className = "tp-key";
    key.textContent = k;
    const val = document.createElement("code");
    val.className = "tp-val";
    val.textContent = typeof v === "string" ? v : JSON.stringify(v);
    row.appendChild(key);
    row.appendChild(val);
    container.appendChild(row);
  }
}

function normalizeContent(content) {
  if (!content) return [];
  if (typeof content === "string") return [{ type: "text", text: content }];
  return content;
}

function plainText(blocks) {
  let out = "";
  for (const b of blocks) {
    if (b.type === "text") out += b.text || "";
    else if (b.type === "thinking") out += b.thinking || "";
  }
  return out;
}

/* Live streaming assistant card, throttled to one frame. */
function renderStreaming() {
  const pane = $("#messages");
  const stick = nearBottom(pane); // sample before any DOM growth
  const msg = state.streaming;
  if (!msg) {
    clearStreaming();
    return;
  }
  let el = state.streamingEl;
  if (!el) {
    el = document.createElement("div");
    el.className = "msg assistant streaming";
    const role = document.createElement("div");
    role.className = "role";
    role.textContent = "assistant";
    el.appendChild(role);
    el.appendChild(document.createElement("div"));
    el.lastChild.className = "body";
    const { live } = ensureLive();
    live.appendChild(el); // streaming tail stays at the very bottom
    state.streamingEl = el;
  }
  const body = el.querySelector(".body");
  body.textContent = "";
  const blocks = normalizeContent(msg.content);
  let text = "";
  for (const b of blocks) {
    // Tool call blocks are intentionally skipped while streaming: they only
    // become final when the message commits, and rendering them here would
    // put a tool card at the bottom that then "jumps" into place. Committed
    // messages and the in-flow execution chips carry the tool cards instead.
    if (b.type === "text") text += b.text || "";
    else if (b.type === "thinking") {
      body.appendChild(makeFold(thinkingTitle(b.thinking), b.thinking || "", false, true));
    }
  }
  const div = document.createElement("div");
  div.className = "md";
  div.innerHTML = mdToHtml(text);
  const cursor = document.createElement("span");
  cursor.className = "streaming-cursor";
  div.appendChild(cursor);
  body.appendChild(div);
  if (stick) pane.scrollTop = pane.scrollHeight;
}

/* Live tool execution cards. Each is inserted into the message flow (just
   before the live region) in the order it runs, and is replaced by its
   committed tool-result message once that arrives. */
function addToolChip(id, name, args, status) {
  if (state.toolChips.has(id)) return;
  const { live } = ensureLive();
  // A real <details> so the card folds natively (like the committed folds).
  const chip = document.createElement("details");
  chip.className = "fold live-chip";
  const sum = document.createElement("summary");
  const dot = document.createElement("span");
  dot.className = "tool-status " + status;
  const label = document.createElement("span");
  label.className = "t-name";
  label.textContent = name || "tool";
  sum.appendChild(dot);
  sum.appendChild(label);
  const preview = toolArgPreview(name, args);
  if (preview) {
    const arg = document.createElement("span");
    arg.className = "t-arg";
    arg.textContent = preview;
    sum.appendChild(arg);
  }
  chip.appendChild(sum);
  if (args && Object.keys(args).length) {
    const c = document.createElement("div");
    c.className = "fold-content";
    c.textContent = JSON.stringify(args, null, 2);
    chip.appendChild(c);
  }
  state.toolChips.set(id, { id, chip, dot, out: null, name, args: args || {}, status });
  followScroll(() => live.before(chip)); // sit after the committed messages
}

// removeChip drops a live card (e.g. once its committed result is in place).
function removeChip(id) {
  const rec = state.toolChips.get(id);
  if (!rec) return;
  rec.chip.remove();
  state.toolChips.delete(id);
}

// clearToolChips removes any remaining live cards for a new run.
function clearToolChips() {
  for (const rec of state.toolChips.values()) {
    rec.chip.remove();
  }
  state.toolChips = new Map();
}

// updateToolChip id: tool_execution_end passes m.result, tool_execution_update
// passes m.partialResult; both are {content:[blocks...]} (or a plain string).
function toolResultText(result) {
  if (result == null) return "";
  if (typeof result === "string") return result;
  if (Array.isArray(result.content)) {
    return plainText(normalizeContent(result.content));
  }
  return "";
}

function updateToolChip(id, result, status) {
  const rec = state.toolChips.get(id);
  if (!rec) return;
  rec.status = status;
  rec.dot.className = "tool-status " + status;
  const text = stripAnsi(toolResultText(result));
  if (text) {
    followScroll(() => {
      if (!rec.out) {
        rec.out = document.createElement("div");
        rec.out.className = "fold-content";
        rec.chip.appendChild(rec.out);
      }
      rec.out.textContent = text;
    });
  }
}

function showPermAsk(m) {
  state.permAsk = m;
  const req = m.request || {};
  const el = $("#perm-detail");
  el.textContent = "";
  const pre = document.createElement("pre");
  pre.textContent =
    "命令: " + (req.command || "") + "\n" +
    "工具: " + (req.toolName || "") + "\n" +
    "路径: " + (req.path || "") + "\n" +
    "说明: " + (req.reason || "") + "\n" +
    "目录: " + (req.cwd || "");
  el.appendChild(pre);
  $("#perm").classList.remove("hidden");
}

/* ---------------- attachments ---------------- */

// humanSize renders a byte count for chips and cards.
function humanSize(n) {
  if (n >= 1 << 30) return (n / (1 << 30)).toFixed(1) + "GiB";
  if (n >= 1 << 20) return (n / (1 << 20)).toFixed(1) + "MiB";
  if (n >= 1 << 10) return (n / (1 << 10)).toFixed(1) + "KiB";
  return n + "B";
}

// uploadFiles stages files via POST /api/uploads; each success lands in
// state.pendingUploads and shows as a chip, to be sent with the next message.
function uploadFiles(files) {
  if (!files || !files.length) return;
  const fd = new FormData();
  for (const f of files) fd.append("file", f, f.name);
  setStatusText("上传中…");
  api("/api/uploads", { method: "POST", body: fd })
    .then((r) => r.json())
    .then((j) => {
      if (j.error) throw new Error(j.error);
      for (const u of j.uploads || []) {
        if (u.error) {
          setStatusText("「" + u.name + "」上传失败: " + u.error, true);
          continue;
        }
        state.pendingUploads.push({ id: u.id, name: u.name, size: u.size, mimeType: u.mimeType });
      }
      renderAttachTray();
      setStatusText("");
    })
    .catch((e) => setStatusText("上传失败: " + String(e.message || e), true));
}

// renderAttachTray redraws the staged-attachment chips above the input.
function renderAttachTray() {
  const tray = $("#attach-tray");
  tray.innerHTML = "";
  for (const u of state.pendingUploads) {
    const chip = document.createElement("span");
    chip.className = "attach-chip";
    const name = document.createElement("span");
    name.className = "name";
    name.textContent = u.name;
    name.title = u.name + " (" + u.mimeType + ")";
    const size = document.createElement("span");
    size.className = "size";
    size.textContent = humanSize(u.size);
    const rm = document.createElement("button");
    rm.textContent = "✕";
    rm.title = "移除附件";
    rm.addEventListener("click", () => {
      state.pendingUploads = state.pendingUploads.filter((x) => x.id !== u.id);
      renderAttachTray();
    });
    chip.append(name, size, rm);
    tray.appendChild(chip);
  }
  tray.classList.toggle("hidden", state.pendingUploads.length === 0);
}

// attachmentFileCard builds the chip shown in a sent user message for a
// reference block (server-side uploads path: /uploads/<id>/<name>).
function attachmentFileCard(text) {
  const firstLine = text.split("\n")[0] || "";
  const m = firstLine.match(/^\[附件 [^\]]+\] (.+)$/);
  if (!m) return null;
  const path = m[1];
  const parts = path.split("/");
  const id = parts[parts.length - 2] || "";
  const name = parts[parts.length - 1] || "file";
  const sizeMatch = text.match(/size=(\d+)/);
  const a = document.createElement("a");
  a.className = "attachment-file";
  a.href = "/api/uploads/" + encodeURIComponent(id) + "/content";
  a.target = "_blank";
  a.rel = "noopener";
  a.textContent = "📄 " + name;
  const meta = document.createElement("span");
  meta.className = "meta";
  meta.textContent = sizeMatch ? humanSize(Number(sizeMatch[1])) : "";
  a.appendChild(meta);
  return a;
}

/* ---------------- composer ---------------- */
function resizeInput(input) {
  input.style.height = "auto";
  input.style.height = Math.min(input.scrollHeight, 160) + "px";
}

// recallHistory browses submitted messages with ArrowUp (dir -1, older) and
// ArrowDown (dir +1, newer). It starts from the most recent submission and
// returns to the draft when reaching the bottom — useful to re-edit a
// message that was interrupted.
function recallHistory(dir) {
  const input = $("#input");
  const n = state.history.length;
  if (n === 0) return;
  if (dir < 0) {
    if (state.historyIdx === -1) {
      state.historyDraft = input.value;
      state.historyIdx = 0;
    } else if (state.historyIdx < n - 1) {
      state.historyIdx++;
    } else {
      return;
    }
  } else {
    if (state.historyIdx > 0) {
      state.historyIdx--;
    } else if (state.historyIdx === 0) {
      state.historyIdx = -1;
    } else {
      return;
    }
  }
  input.value = state.historyIdx === -1 ? state.historyDraft : state.history[state.historyIdx];
  const len = input.value.length;
  input.setSelectionRange(len, len);
  resizeInput(input);
}

function sendMessage() {
  const input = $("#input");
  const text = input.value.trim();
  const attachments = state.pendingUploads.map((u) => u.id);
  if ((!text && !attachments.length) || state.busy) return;
  input.disabled = true;
  state.history.unshift(text);
  if (state.history.length > 50) state.history.pop();
  state.historyIdx = -1;
  api("/api/prompt", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    credentials: "same-origin",
    body: JSON.stringify(attachments.length ? { text, attachments } : { text }),
  })
    .then((r) => {
      if (r.status === 403) {
        // Session is read-only: another window / the TUI is using it. Queue
        // for control and surface the explicit force-takeover affordance.
        setReadOnly(true);
        setStatusText("会话正被其他窗口使用（只读），正在请求接管…可点「强制夺取」立即接管", true);
        claimControl();
        throw null; // already surfaced by claimControl
      }
      if (r.status === 409) throw new Error("agent 忙，请稍候");
      if (!r.ok) return r.json().then((j) => { throw new Error(j.error || ("发送失败 (" + r.status + ")")); });
      // 乐观置忙：202 到首个 agent 事件之间输入保持禁用，避免短暂可再次提交
      setBusy(true);
      input.value = "";
      resizeInput(input);
      state.pendingUploads = [];
      renderAttachTray();
    })
    .catch((e) => { if (e) setStatusText(String(e.message || e), true); })
    .finally(() => { input.disabled = state.busy; $("#send-btn").disabled = state.busy; $("#attach-btn").disabled = state.busy; });
}

// claimControl requests write control of the current session: owned
// immediately when uncontended, otherwise queued (FIFO) until the current
// owner switches away or disconnects.
function claimControl() {
  api("/api/session/claim", { method: "POST" })
    .then((r) => r.json())
    .then((j) => {
      if (j.owned) {
        setReadOnly(false);
        setStatusText("已获得会话控制权，可以继续操作");
      } else if (j.queued) {
        setReadOnly(true);
        setStatusText("已排队：等待当前使用窗口让出该会话后自动接管，或点「强制夺取」立即接管");
      } else {
        setStatusText("会话控制权请求失败", true);
      }
    })
    .catch((e) => setStatusText("接管失败: " + String(e.message || e)));
}

// setReadOnly toggles the window's read-only affordance: when another window /
// the TUI holds the session, the 强制夺取 button appears so the user can
// deliberately take over instead of waiting forever for the old owner.
function setReadOnly(readOnly) {
  state.readOnly = readOnly;
  // 夺取按钮属 auth/多窗口仲裁能力（桌面单窗口后端恒 writable，按钮不出现）
  $("#takeover-btn").classList.toggle("hidden", !readOnly || !caps.auth);
}

// takeoverControl explicitly, deliberately forces write control of the current
// session to this window, releasing whoever owns it now (强夺). This exists so
// a window that is blocked/queued does not have to hunt down which window
// holds the lock.
async function takeoverControl() {
  if (!(await confirmDialog("强制夺取将立即释放当前持有窗口对本会话的控制权，由本窗口接管。确定？", { danger: true, confirmText: "夺取" }))) {
    return;
  }
  api("/api/session/takeover", { method: "POST" })
    .then((r) => r.json())
    .then((j) => {
      if (j.owned) {
        setReadOnly(false);
        setStatusText(j.prevOwner ? "已强制夺取控制权（原持有者: " + j.prevOwner + "）" : "已获得会话控制权");
        fetchStatus();
      } else {
        setStatusText("强制夺取失败", true);
      }
    })
    .catch((e) => setStatusText("强制夺取失败: " + String(e.message || e)));
}

/* ---------------- Skills panel ---------------- */

// installSkillZip 上传技能 zip → dry-run 预览 → 用户确认 → 安装并热刷新。
async function installSkillZip(file) {
  if (!file) return;
  try {
    setStatusText("上传技能包…");
    const fd = new FormData();
    fd.append("file", file, file.name);
    const up = await api("/api/uploads", { method: "POST", body: fd }).then((r) => r.json());
    if (up.error) throw new Error(up.error);
    const u = (up.uploads || []).find((x) => !x.error);
    if (!u) throw new Error("上传失败");
    const applyURL = "/api/uploads/" + u.id + "/apply";
    const dry = await api(applyURL, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ kind: "skills-zip" }),
    }).then((r) => r.json());
    if (!dry.ok) throw new Error(dry.error || "解析失败");
    if (!(await confirmDialog(dry.diff + "\n\n安装到全局技能目录并热刷新？"))) return;
    const done = await api(applyURL, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ kind: "skills-zip", confirm: true }),
    }).then((r) => r.json());
    if (!done.ok) throw new Error(done.error || "安装失败");
    setStatusText(done.error ? "已安装但刷新失败: " + done.error : "技能已安装: " + (done.installed || []).join(", "), !!done.error);
    openSkills(); // 刷新面板
  } catch (e) {
    setStatusText("安装失败: " + String(e.message || e), true);
  }
}

function openSkills() {
  const body = $("#settings-body");
  body.textContent = "";
  const loading = document.createElement("div");
  loading.className = "loading-line";
  loading.textContent = "加载中…";
  body.appendChild(loading);
  Promise.all([
    api("/api/skills", { credentials: "same-origin" }),
    api("/api/session/skills", { credentials: "same-origin" }),
  ])
    .then(([listRes, sessRes]) =>
      Promise.all([listRes.ok ? listRes.json() : null, sessRes.ok ? sessRes.json() : null])
    )
    .then(([list, sess]) => {
      if (state.settingsTab !== "skills") return;
      renderSkillsModal(body, list, sess);
    })
    .catch((e) => {
      if (state.settingsTab !== "skills") return;
      body.textContent = String(e.message || e);
    });
}

function renderSkillsModal(body, list, sess) {
  body.textContent = "";

  // 安装技能包：上传 zip → dry-run 预览 → 确认后安装并热刷新。
  const installSec = document.createElement("div");
  installSec.className = "mesh-section";
  const installTitle = document.createElement("div");
  installTitle.className = "mesh-section-title";
  installTitle.textContent = "安装技能包";
  installSec.appendChild(installTitle);
  const installBtn = document.createElement("button");
  installBtn.textContent = "⇪ 从 zip 安装";
  installBtn.title = "上传技能 zip 包（SKILL.md + 资源），安装到全局技能目录并热刷新";
  installBtn.addEventListener("click", () => $("#skill-zip-input").click());
  installSec.appendChild(installBtn);
  body.appendChild(installSec);

  // 本会话：当前 AgentSession 实际加载的技能（skill 工具背后的集合）。
  const sessSec = document.createElement("div");
  sessSec.className = "mesh-section";
  const sessTitle = document.createElement("div");
  sessTitle.className = "mesh-section-title";
  sessTitle.textContent = "本会话";
  sessSec.appendChild(sessTitle);
  const sessionSkills = (sess && sess.skills) || [];
  if (!sessionSkills.length) {
    const p = document.createElement("div");
    p.className = "mesh-muted";
    p.textContent = "本会话未加载任何技能（技能目录为空）。模型可用的技能见下方「已安装」列表。";
    sessSec.appendChild(p);
  } else {
    const p = document.createElement("div");
    p.className = "mesh-muted";
    p.textContent = "这些技能已注入本会话：模型可通过 skill 工具加载其正文，或用 /skill:name 直接触发。";
    sessSec.appendChild(p);
    for (const sk of sessionSkills) sessSec.appendChild(skillRow(sk, false));
  }
  body.appendChild(sessSec);

  // 已安装技能（文件系统发现结果）。
  const installed = (list && list.skills) || [];
  const sec = document.createElement("div");
  sec.className = "mesh-section";
  const sh = document.createElement("div");
  sh.className = "mesh-section-title";
  sh.textContent = installed.length ? "已安装 " + installed.length + " 个" : "未发现已安装技能";
  sec.appendChild(sh);
  for (const sk of installed) sec.appendChild(skillRow(sk, true));
  body.appendChild(sec);

  // 发现目录。
  if (list && list.dirs && list.dirs.length) {
    const dirs = document.createElement("div");
    dirs.className = "mcp-tools";
    dirs.textContent = "发现目录:\n" + list.dirs.map((d) => "  " + d).join("\n");
    body.appendChild(dirs);
  }
}

// skillRow renders one skill line: name + one-line-clamped description +
// invocation badge. Installed skills additionally get a global enable/disable
// toggle and a delete button (session rows are read-only).
function skillRow(sk, installed) {
  const row = document.createElement("div");
  row.className = "skill-sess-row";
  const name = document.createElement("span");
  name.className = "skill-sess-name";
  name.textContent = sk.name;
  name.title = sk.location;
  row.appendChild(name);
  const desc = document.createElement("span");
  desc.className = "skill-sess-desc";
  desc.textContent = sk.description || "";
  desc.title = sk.description || "";
  row.appendChild(desc);
  const badge = document.createElement("span");
  badge.className = "mesh-badge " + (sk.disabled ? "no" : sk.disableModelInvocation ? "warn" : "ok");
  badge.textContent = sk.disabled ? "已全局停用" : sk.disableModelInvocation ? "仅手动" : "可模型调用";
  row.appendChild(badge);
  if (installed) {
    const toggle = document.createElement("button");
    toggle.textContent = sk.disabled ? "启用" : "停用";
    toggle.title = sk.disabled ? "从全局禁用列表移除，恢复模型调用" : "全局停用该技能（写入 settings）";
    toggle.addEventListener("click", async () => {
      toggle.disabled = true;
      try {
        const r = await api("/api/skills/" + encodeURIComponent(sk.name) + "/enabled", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ enabled: !!sk.disabled }),
        });
        if (!r.ok) throw new Error((await r.json()).error || "设置失败");
        openSkills();
      } catch (e) {
        setStatusText("技能开关失败：" + (e.message || e), true);
        toggle.disabled = false;
      }
    });
    row.appendChild(toggle);
    const del = document.createElement("button");
    del.textContent = "✕";
    del.title = "删除该技能目录（不可恢复）";
    del.addEventListener("click", async () => {
      if (!(await confirmDialog("删除技能 " + sk.name + "？其目录将被移除，不可恢复。", { danger: true, confirmText: "删除" }))) return;
      del.disabled = true;
      try {
        const r = await api("/api/skills/" + encodeURIComponent(sk.name), { method: "DELETE" });
        if (!r.ok) throw new Error((await r.json()).error || "删除失败");
        openSkills();
      } catch (e) {
        setStatusText("技能删除失败：" + (e.message || e), true);
        del.disabled = false;
      }
    });
    row.appendChild(del);
  }
  return row;
}

/* ---------------- 设置中心：模型 / MCP / 技能 ---------------- */
const settingsTabs = Object.assign(
  { models: "模型", keys: "密钥", advisor: "顾问", auto: "定时任务", mcp: "MCP 服务器", skills: "技能", mesh: "Mesh 网络" },
  caps.permPolicy ? { perm: "权限策略" } : {} // ⛨ 权限策略（桌面能力）
);
let settingsModelProvider = ""; // 模型 tab 当前选中的 provider

function openSettings(tab) {
  tab = tab || "models";
  if (!(tab in settingsTabs)) tab = "models";
  state.settingsTab = tab; // 异步渲染前校验，防止慢响应覆盖后点开的 tab
  $("#settings").classList.remove("hidden");
  for (const el of document.querySelectorAll(".settings-tab")) {
    el.classList.toggle("current", el.dataset.tab === tab);
  }
  $("#settings-title").textContent = settingsTabs[tab];
  if (tab === "models") loadSettingsModels();
  else if (tab === "keys") loadSettingsKeys();
  else if (tab === "advisor") loadSettingsAdvisor();
  else if (tab === "auto") loadSettingsAuto();
  else if (tab === "mcp") openMcp();
  else if (tab === "mesh") {
    if (caps.meshControl) openMeshDesktop(); // 桌面：运行开关 + 权限配置
    else openMesh();
  }
  else if (tab === "perm") loadSettingsPerm(); // 仅 caps.permPolicy 时可进入
  else openSkills();
}

// 模型 tab：左列 provider 分组，右列该 provider 的模型行（对照桌面端模型设置页）
function loadSettingsModels() {
  const body = $("#settings-body");
  body.textContent = "";
  const loading = document.createElement("div");
  loading.className = "loading-line";
  loading.textContent = "加载中…";
  body.appendChild(loading);
  // 只展示 models.json 里配置过的供应商；内置未配置的不出现
  const tab = state.settingsTab;
  api("/api/config/models", { credentials: "same-origin" })
    .then((r) => (r.ok ? r.json() : []))
    .then((custom) => {
      if (state.settingsTab !== tab) return;
      renderSettingsModels(Array.isArray(custom) ? custom : []);
    })
    .catch((e) => {
      if (state.settingsTab !== tab) return;
      body.textContent = "加载模型失败：" + (e.message || e);
    });
}

function renderSettingsModels(custom) {
  const body = $("#settings-body");
  body.textContent = "";
  const customMap = new Map(custom.map((m) => [m.provider + "/" + m.id, m]));
  const providers = [...new Set(custom.map((m) => m.provider))];
  if (!settingsModelProvider || !providers.includes(settingsModelProvider)) {
    settingsModelProvider = providers[0] || "";
  }

  const wrap = document.createElement("div");
  wrap.className = "model-split";
  const nav = document.createElement("div");
  nav.className = "model-providers";

  // 顶部默认模型选择（独立整行，位于双列布局之上）：settings 管下次启动，
  // /api/model 管当前会话（双写）
  const defBar = document.createElement("div");
  defBar.className = "default-model-bar";
  const defLabel = document.createElement("span");
  defLabel.textContent = "默认模型";
  defBar.appendChild(defLabel);
  const defSel = createSelect({ placeholder: "未设置默认模型", searchable: false });
  const defFill = () => {
    api("/api/config/settings", { credentials: "same-origin" })
      .then((r) => (r.ok ? r.json() : null))
      .then((doc) => {
        const st = doc && doc.settings ? doc.settings : null;
        const cur = st && st.defaultProvider && st.defaultModel ? st.defaultProvider + "/" + st.defaultModel : "";
        const opts = [];
        if (cur) opts.push(cur);
        for (const m of state.models) {
          if (m.available !== false && !opts.includes(m.spec)) opts.push(m.spec);
        }
        defSel.setOptions(opts);
        defSel.value = cur;
      })
      .catch(() => {});
  };
  defFill();
  defBar.appendChild(defSel);
  defBar.title = "新会话/下次启动使用的模型；修改后当前会话立即切换";
  defSel.addEventListener("change", () => {
    if (!defSel.value) return;
    applyDefaultModel(defSel.value, true).then(loadModels).catch((e) => setStatusText(String(e.message || e), true));
  });

  for (const p of providers) {
    const b = document.createElement("button");
    b.className = "model-provider" + (p === settingsModelProvider ? " current" : "");
    b.textContent = p;
    b.addEventListener("click", () => {
      settingsModelProvider = p;
      renderSettingsModels(custom);
    });
    nav.appendChild(b);
  }
  // 单独的"添加供应商"入口：进目录向导（选厂商 → 凭据 → 完成）
  const addProv = document.createElement("button");
  addProv.className = "model-provider add";
  addProv.textContent = "＋ 添加供应商";
  addProv.title = "从内置厂商目录选择，或添加自定义 OpenAI 兼容服务";
  addProv.addEventListener("click", () => openProviderWizard());
  nav.appendChild(addProv);

  const list = document.createElement("div");
  list.className = "model-list-panel";
  const head = document.createElement("div");
  head.className = "model-list-head";
  const title = document.createElement("div");
  title.className = "mesh-section-title";
  const count = custom.filter((m) => m.provider === settingsModelProvider).length;
  title.textContent = settingsModelProvider
    ? settingsModelProvider + " · " + count + " 个模型"
    : "尚未配置任何自定义模型";
  head.appendChild(title);
  const add = document.createElement("button");
  add.className = "primary";
  add.textContent = "＋ 添加模型";
  add.addEventListener("click", () => openModelForm(null));
  head.appendChild(add);
  list.appendChild(head);

  for (const m of custom) {
    if (m.provider !== settingsModelProvider) continue;
    list.appendChild(modelRow(m, customMap.get(m.provider + "/" + m.id) || null));
  }
  // 空状态：说明自定义模型与内置厂商的分工，给出向导入口
  if (!custom.length) {
    const empty = document.createElement("div");
    empty.className = "empty-state";
    const icon = document.createElement("div");
    icon.className = "empty-state-icon";
    icon.textContent = "◇";
    empty.appendChild(icon);
    const line1 = document.createElement("p");
    line1.textContent = "还没有自定义供应商";
    empty.appendChild(line1);
    const line2 = document.createElement("p");
    line2.className = "muted";
    line2.textContent = "从内置厂商目录添加（只需粘贴 API key），或手动录入自定义 OpenAI 兼容服务。内置厂商配好密钥后即可直接使用，无需在此出现。";
    empty.appendChild(line2);
    const cta = document.createElement("button");
    cta.className = "primary";
    cta.textContent = "从目录添加供应商";
    cta.addEventListener("click", () => openProviderWizard());
    empty.appendChild(cta);
    list.appendChild(empty);
  }
  body.appendChild(defBar);
  wrap.appendChild(nav);
  wrap.appendChild(list);
  body.appendChild(wrap);
}

function modelRow(m, custom) {
  const row = document.createElement("div");
  row.className = "model-row";
  const info = document.createElement("div");
  info.className = "model-row-info";
  const nameLine = document.createElement("div");
  nameLine.className = "model-row-name";
  const name = document.createElement("span");
  name.textContent = m.id;
  nameLine.appendChild(name);
  const badges = document.createElement("span");
  badges.className = "menu-badges";
  if ((m.input || []).includes("image")) badges.appendChild(menuBadge("视觉"));
  if (m.reasoning) badges.appendChild(menuBadge("推理"));
  if (m.contextWindow >= 1e6) badges.appendChild(menuBadge("1M"));
  if (badges.childNodes.length) nameLine.appendChild(badges);
  info.appendChild(nameLine);
  const sub = document.createElement("div");
  sub.className = "model-row-sub";
  sub.textContent = (m.api || "") + (m.contextWindow ? " · " + fmtNum(m.contextWindow) + " ctx" : "");
  info.appendChild(sub);
  row.appendChild(info);

  const ops = document.createElement("div");
  ops.className = "model-row-ops";
  const edit = document.createElement("button");
  edit.textContent = "编辑";
  if (custom) {
    edit.addEventListener("click", () => openModelForm(custom));
  } else {
    edit.disabled = true;
    edit.title = "内置模型不可编辑";
  }
  ops.appendChild(edit);
  const del = document.createElement("button");
  del.textContent = "删除";
  if (custom) {
    del.addEventListener("click", async () => {
      if (!(await confirmDialog("删除模型 " + m.provider + "/" + m.id + "？", { danger: true, confirmText: "删除" }))) return;
      del.disabled = true;
      api("/api/config/models/" + encodeURIComponent(m.provider) + "/" + encodeURIComponent(m.id), { method: "DELETE" })
        .then(async (r) => {
          if (!r.ok) throw new Error((await r.json()).error || "删除失败");
          setStatusText("已删除 " + m.provider + "/" + m.id);
          loadSettingsModels();
        })
        .catch((e) => {
          setStatusText(String(e.message || e), true);
          del.disabled = false;
        });
    });
  } else {
    del.disabled = true;
    del.title = "内置模型不可删除";
  }
  ops.appendChild(del);
  row.appendChild(ops);
  return row;
}

// 添加/编辑模型弹窗：编辑时用自定义模型的完整字段预填（含 baseUrl）；
// 添加模式下供应商标识命中目录时自动带入端点与 API 格式
let mfEditing = false;    // 本轮是编辑还是添加（决定目录带入是否生效）
let mfApiTouched = false; // 用户是否手动改过 API 格式（带入只补默认值）

function openModelForm(m) {
  mfEditing = !!m;
  mfApiTouched = false;
  $("#model-form-title").textContent = m ? "编辑模型" : "添加模型";
  $("#mf-provider").value = m ? m.provider : (settingsModelProvider || "");
  $("#mf-id").value = m ? m.id : "";
  $("#mf-baseurl").value = m && m.baseUrl ? m.baseUrl : "";
  $("#mf-api").value = (m && m.api) || "openai-completions";
  $("#mf-ctx").value = m && m.contextWindow ? m.contextWindow : "";
  $("#mf-max").value = m && m.maxTokens ? m.maxTokens : "";
  $("#mf-in-image").checked = !!(m && (m.input || []).includes("image"));
  $("#mf-reasoning").checked = !!(m && m.reasoning);
  setModelFormHint("");
  clearFormErrors($("#model-form"));
  if (!m) maybePrefillFromCatalog();
  $("#model-form").classList.remove("hidden");
  // 保存按钮按本轮打开的模型重绑，避免闭包串味
  const save = $("#mf-save");
  const clone = save.cloneNode(true);
  save.replaceWith(clone);
  clone.addEventListener("click", () => saveModelForm(m));
}

// setModelFormHint 表单提示行：目录带入说明或校验摘要
function setModelFormHint(text) {
  const hint = $("#mf-hint");
  if (!text) {
    hint.textContent = "";
    hint.classList.add("hidden");
    return;
  }
  hint.textContent = text;
  hint.classList.remove("hidden");
}

// setFieldError 控件级错误态：.is-error + aria-invalid（输入时由监听清除）
function setFieldError(el, on) {
  if (!el) return;
  el.classList.toggle("is-error", !!on);
  if (on) el.setAttribute("aria-invalid", "true");
  else el.removeAttribute("aria-invalid");
}

// clearFormErrors 清空容器内全部错误态
function clearFormErrors(root) {
  root.querySelectorAll(".is-error").forEach((el) => setFieldError(el, false));
}

// maybePrefillFromCatalog 添加模式下供应商标识命中内置目录时自动带入 Base URL
// 与 API 格式：只补空缺，不覆盖已填内容，带入情况写进提示行
async function maybePrefillFromCatalog() {
  const provider = $("#mf-provider").value.trim().toLowerCase();
  if (!provider) return;
  let providers;
  try {
    providers = await loadProvidersCatalog();
  } catch (_) {
    return;
  }
  const p = providers.find((x) => x.id.toLowerCase() === provider);
  const bits = [];
  if (p && p.baseUrl && !$("#mf-baseurl").value.trim()) {
    $("#mf-baseurl").value = p.baseUrl;
    bits.push("Base URL 已按目录带入");
  }
  if (p && !mfApiTouched) {
    try {
      const models = await loadAllModelsCatalog();
      const mine = models.find((x) => x.provider === p.id && x.api);
      if (mine && $("#mf-api").value !== mine.api) {
        $("#mf-api").value = mine.api;
        bits.push("API 格式已按目录带入");
      }
    } catch (_) { /* 目录拉取失败不影响手填 */ }
  }
  if (bits.length) setModelFormHint(bits.join("，") + "；仍可手动修改。");
}

function saveModelForm(orig) {
  const provider = $("#mf-provider").value.trim();
  const id = $("#mf-id").value.trim();
  const baseUrl = $("#mf-baseurl").value.trim();
  // 内联校验：缺啥标啥，首个错误控件聚焦
  let bad = null;
  if (!provider) bad = $("#mf-provider");
  else if (/[\s/]/.test(provider)) bad = $("#mf-provider");
  if (!bad && !id) bad = $("#mf-id");
  if (bad) {
    setFieldError(bad, true);
    bad.focus();
    setModelFormHint(/[\s/]/.test(provider) ? "供应商标识不能包含空格或斜杠。" : "请填写供应商标识与模型 ID。");
    return;
  }
  // 目录外的自定义供应商必须有端点；目录内厂商可留空走默认端点
  const known = providersCatalogCache.some((p) => p.id.toLowerCase() === provider.toLowerCase());
  if (!orig && !known && !baseUrl) {
    setFieldError($("#mf-baseurl"), true);
    $("#mf-baseurl").focus();
    setModelFormHint("自定义供应商需要填写 Base URL（目录内厂商可留空，自动使用默认端点）。");
    return;
  }
  setModelFormHint("");
  const input = [];
  if ($("#mf-in-text").checked) input.push("text");
  if ($("#mf-in-image").checked) input.push("image");
  const def = {
    id: id,
    name: id,
    api: $("#mf-api").value,
    provider: provider,
    baseUrl: baseUrl,
    contextWindow: parseInt($("#mf-ctx").value, 10) || 0,
    maxTokens: parseInt($("#mf-max").value, 10) || 0,
    input: input,
    reasoning: $("#mf-reasoning").checked,
  };
  if (orig && orig.cost) def.cost = orig.cost; // 编辑保留原计费配置
  // 改名编辑带 previous（旧 provider/id），后端替换旧条目而非追加重复
  let url = "/api/config/models";
  if (orig && (orig.provider !== provider || orig.id !== id)) {
    url += "?previous=" + encodeURIComponent(orig.provider + "/" + orig.id);
  }
  api(url, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(def),
  })
    .then(async (r) => {
      if (!r.ok) throw new Error((await r.json()).error || "保存失败");
      $("#model-form").classList.add("hidden");
      setStatusText("模型已保存：" + provider + "/" + id);
      // 全局刷新：设置面板 / 可用模型列表 / 当前模型按钮与徽标
      loadSettingsModels();
      loadModels();
      fetchStatus();
    })
    .catch((e) => setStatusText(String(e.message || e), true));
}

/* ---------------- 添加供应商向导（设置 → 模型 tab 入口） ----------------
   目录选厂商 → 凭据与模型 → 完成，与首跑向导同一交互骨架：内置厂商只补 key
   （目录模型自动可用），自定义厂商单列紧凑表单一次填完；写路径复用
   auth/models API，保存即热生效。 */

const pwState = {
  step: 1, provider: null, custom: false, name: "", key: "",
  baseUrl: "", modelId: "", apiType: "openai-completions",
  ctx: "", max: "", vision: false, reasoning: false, modelSpec: "",
  elName: null, elBaseUrl: null, elModelId: null, elKey: null,
};

function openProviderWizard() {
  Object.assign(pwState, {
    step: 1, provider: null, custom: false, name: "", key: "",
    baseUrl: "", modelId: "", apiType: "openai-completions",
    ctx: "", max: "", vision: false, reasoning: false, modelSpec: "",
    elName: null, elBaseUrl: null, elModelId: null, elKey: null,
  });
  renderProviderWizard();
  $("#provider-wizard").classList.remove("hidden");
}

function closeProviderWizard() {
  $("#provider-wizard").classList.add("hidden");
}

function renderProviderWizard() {
  const body = $("#pw-body");
  body.textContent = "";
  body.appendChild(pwStepBar(pwState.step));
  const pane = document.createElement("div");
  pane.className = "pw-pane";
  body.appendChild(pane);
  if (pwState.step === 1) renderPwProviders(pane);
  else if (pwState.step === 2) renderPwCredentials(pane);
  else renderPwDone(pane);
}

// pwStepBar 步骤指示条（三步：选厂商 / 凭据与模型 / 完成）
function pwStepBar(cur) {
  const bar = document.createElement("div");
  bar.className = "setup-steps";
  for (const [i, label] of ["选厂商", "凭据与模型", "完成"].entries()) {
    const s = document.createElement("span");
    s.className = "setup-step" + (i + 1 === cur ? " current" : "") + (i + 1 < cur ? " done" : "");
    s.textContent = i + 1 + ". " + label;
    bar.appendChild(s);
  }
  return bar;
}

// pwField 单行输入字段：写入 pwState 并暴露元素引用（校验时标错误态）
function pwField(labelText, placeholder, onInput, type) {
  const field = document.createElement("label");
  field.className = "setup-field";
  const span = document.createElement("span");
  span.textContent = labelText;
  const input = document.createElement("input");
  input.type = type || "text";
  input.placeholder = placeholder;
  input.spellcheck = false;
  input.autocomplete = "off";
  input.addEventListener("input", () => {
    onInput(input.value);
    setFieldError(input, false);
  });
  field.appendChild(span);
  field.appendChild(input);
  return { field, input };
}

// pwKeyField API key 输入行（password，等宽点阵）
function pwKeyField() {
  const f = pwField("API key", "sk-…", (v) => (pwState.key = v.trim()), "password");
  pwState.elKey = f.input;
  return f.field;
}

// renderPwProviders 第①步：内置厂商宫格（已配密钥排前）+ 自定义入口
function renderPwProviders(pane) {
  const hint = document.createElement("p");
  hint.className = "muted";
  hint.textContent = "从内置厂商目录选择（只需粘贴 API key），或添加自定义 OpenAI 兼容服务。";
  pane.appendChild(hint);
  const grid = document.createElement("div");
  grid.className = "setup-providers";
  const loading = document.createElement("div");
  loading.className = "loading-line";
  loading.textContent = "加载厂商目录…";
  grid.appendChild(loading);
  pane.appendChild(grid);
  loadProvidersCatalog()
    .then((providers) => {
      if ($("#provider-wizard").classList.contains("hidden")) return; // 向导已关闭
      grid.textContent = "";
      const sorted = providers.slice().sort((a, b) => (b.keyConfigured ? 1 : 0) - (a.keyConfigured ? 1 : 0));
      for (const p of sorted) {
        if (p.id === "local" || p.builtin === false) continue; // 向导只列内置厂商，自定义条目走下方入口
        const btn = document.createElement("button");
        btn.type = "button";
        btn.className = "setup-provider";
        if (p.keyConfigured) {
          const ok = document.createElement("span");
          ok.className = "menu-badge";
          ok.textContent = "已配密钥";
          btn.appendChild(ok);
        }
        const name = document.createElement("span");
        name.textContent = p.name || p.id;
        btn.appendChild(name);
        btn.addEventListener("click", () => {
          pwState.provider = p;
          pwState.custom = false;
          pwState.step = 2;
          renderProviderWizard();
        });
        grid.appendChild(btn);
      }
      const custom = document.createElement("button");
      custom.type = "button";
      custom.className = "setup-provider setup-provider-custom";
      custom.textContent = "自定义 OpenAI 兼容服务";
      custom.title = "聚合站 / 自建网关：Base URL、模型与密钥一次配完";
      custom.addEventListener("click", () => {
        pwState.custom = true;
        pwState.provider = null;
        pwState.step = 2;
        renderProviderWizard();
      });
      grid.appendChild(custom);
    })
    .catch((e) => {
      grid.textContent = "";
      const err = document.createElement("p");
      err.className = "error";
      err.textContent = "加载厂商目录失败：" + (e.message || e);
      grid.appendChild(err);
    });
}

// renderPwCredentials 第②步：内置厂商补 key（附端点提示、模型预览与目录外
// 模型入口）；自定义厂商走单列紧凑表单
function renderPwCredentials(pane) {
  if (pwState.custom) return renderPwCustomForm(pane);
  const p = pwState.provider;
  const sub = document.createElement("p");
  sub.className = "muted";
  sub.textContent = "粘贴 " + (p.name || p.id) + " 的 API key，保存后立即热生效。";
  pane.appendChild(sub);

  const form = document.createElement("div");
  form.className = "setup-form";
  form.appendChild(pwKeyField());
  pane.appendChild(form);

  // 端点与环境变量兜底提示
  const note = document.createElement("p");
  note.className = "muted setup-note";
  const bits = [];
  if (p.baseUrl) bits.push("端点 " + p.baseUrl + " 已按厂商自动使用，无需填写");
  if ((p.envKeys || []).length) bits.push("也可改用环境变量 " + p.envKeys.join(" / "));
  note.textContent = bits.join("；");
  pane.appendChild(note);

  // 该厂商的内置模型预览：保存 key 后即可用的清单
  const preview = document.createElement("div");
  preview.className = "pw-preview";
  const pvTitle = document.createElement("div");
  pvTitle.className = "mesh-section-title";
  pvTitle.textContent = "将启用的内置模型";
  preview.appendChild(pvTitle);
  const pvLoading = document.createElement("div");
  pvLoading.className = "loading-line";
  pvLoading.textContent = "加载模型目录…";
  preview.appendChild(pvLoading);
  pane.appendChild(preview);
  loadAllModelsCatalog()
    .then((models) => {
      if ($("#provider-wizard").classList.contains("hidden")) return;
      pvLoading.remove();
      const mine = models.filter((m) => m.provider === p.id);
      if (!mine.length) {
        const none = document.createElement("p");
        none.className = "muted";
        none.textContent = "该厂商暂无内置模型，保存密钥后可在「添加模型」里手动录入。";
        preview.appendChild(none);
        return;
      }
      const chips = document.createElement("div");
      chips.className = "pw-model-chips";
      for (const m of mine) {
        const chip = document.createElement("span");
        chip.className = "pw-model-chip";
        chip.textContent = m.id;
        chips.appendChild(chip);
      }
      preview.appendChild(chips);
    })
    .catch(() => pvLoading.remove());

  // 目录里没有要用的模型 → 直接进添加模型表单（供应商标识已预填）
  const extra = document.createElement("button");
  extra.type = "button";
  extra.className = "ghost-btn pw-extra";
  extra.textContent = "目录里没有要用的模型？手动添加 →";
  extra.addEventListener("click", () => {
    closeProviderWizard();
    settingsModelProvider = p.id;
    openModelForm(null);
  });
  pane.appendChild(extra);
  const warn = document.createElement("p");
  warn.className = "pw-warn hidden";
  pane.appendChild(warn);
  pane.appendChild(pwNav("保存密钥并启用", applyProviderWizard));
}

// renderPwCustomForm 自定义厂商单列表单：标识 / Base URL / API 格式 / 模型 ID
// + 折叠高级项（合理默认），密钥一并保存；字段即时校验
function renderPwCustomForm(pane) {
  const sub = document.createElement("p");
  sub.className = "muted";
  sub.textContent = "聚合站 / 自建网关：Base URL 与模型 ID 一次配完，保存即热生效。";
  pane.appendChild(sub);
  const form = document.createElement("div");
  form.className = "setup-form";
  const nameF = pwField("供应商标识（provider）", "如 my-gateway，字母数字与连字符", (v) => (pwState.name = v.trim().toLowerCase()));
  pwState.elName = nameF.input;
  form.appendChild(nameF.field);
  const urlF = pwField("Base URL", "https://api.example.com/v1", (v) => (pwState.baseUrl = v.trim()));
  pwState.elBaseUrl = urlF.input;
  form.appendChild(urlF.field);
  const apiRow = document.createElement("label");
  apiRow.className = "setup-field";
  const apiSpan = document.createElement("span");
  apiSpan.textContent = "API 格式";
  const apiSel = createSelect({
    options: [
      ["openai-completions", "Chat Completions（最常见）"],
      ["openai-responses", "OpenAI Responses"],
      ["anthropic-messages", "Anthropic Messages"],
    ],
    value: pwState.apiType,
    searchable: false,
  });
  apiSel.addEventListener("change", () => {
    pwState.apiType = apiSel.value;
    setFieldError(apiSel, false);
  });
  apiRow.appendChild(apiSpan);
  apiRow.appendChild(apiSel);
  form.appendChild(apiRow);
  const idF = pwField("模型 ID", "服务商标明的模型名，如 deepseek-v4", (v) => (pwState.modelId = v.trim()));
  pwState.elModelId = idF.input;
  form.appendChild(idF.field);
  // 高级项折叠：上下文 / 最大输出 / 视觉 / 推理（有合理默认，多数场景不用动）
  const adv = document.createElement("details");
  adv.className = "pw-advanced";
  const advSummary = document.createElement("summary");
  advSummary.textContent = "高级选项（可选）";
  adv.appendChild(advSummary);
  const advGrid = document.createElement("div");
  advGrid.className = "pw-adv-grid";
  advGrid.appendChild(pwField("上下文窗口（tokens）", "默认 128000", (v) => (pwState.ctx = v.trim())).field);
  advGrid.appendChild(pwField("最大输出（tokens）", "默认 8192", (v) => (pwState.max = v.trim())).field);
  const checks = document.createElement("div");
  checks.className = "form-row";
  const img = document.createElement("label");
  img.className = "form-check";
  const imgCk = document.createElement("input");
  imgCk.type = "checkbox";
  imgCk.checked = pwState.vision;
  imgCk.addEventListener("change", () => (pwState.vision = imgCk.checked));
  img.appendChild(imgCk);
  img.appendChild(document.createTextNode(" 支持图片（视觉）"));
  const rsn = document.createElement("label");
  rsn.className = "form-check";
  const rsnCk = document.createElement("input");
  rsnCk.type = "checkbox";
  rsnCk.checked = pwState.reasoning;
  rsnCk.addEventListener("change", () => (pwState.reasoning = rsnCk.checked));
  rsn.appendChild(rsnCk);
  rsn.appendChild(document.createTextNode(" 推理模型"));
  checks.append(img, rsn);
  advGrid.appendChild(checks);
  adv.appendChild(advGrid);
  form.appendChild(adv);
  form.appendChild(pwKeyField());
  pane.appendChild(form);
  const warn = document.createElement("p");
  warn.className = "pw-warn hidden";
  pane.appendChild(warn);
  pane.appendChild(pwNav("保存并启用", applyProviderWizard));
}

// pwNav 向导底部按钮行（返回 / 主按钮，保存期间主按钮转加载态）
function pwNav(primaryText, onPrimary) {
  const row = document.createElement("div");
  row.className = "setup-nav";
  const back = document.createElement("button");
  back.type = "button";
  back.textContent = "上一步";
  back.addEventListener("click", () => {
    pwState.step = 1;
    renderProviderWizard();
  });
  row.appendChild(back);
  const next = document.createElement("button");
  next.type = "button";
  next.className = "primary";
  next.textContent = primaryText;
  next.addEventListener("click", () => onPrimary(next));
  row.appendChild(next);
  return row;
}

// applyProviderWizard 校验并写入：内置只写 auth，自定义先写模型再写 auth；
// 保存期间按钮转加载态，失败内联提示
async function applyProviderWizard(btn) {
  const warn = $("#pw-body .pw-warn");
  const showWarn = (msg) => {
    if (!warn) {
      setStatusText(msg, true);
      return;
    }
    warn.textContent = msg;
    warn.classList.remove("hidden");
  };
  if (pwState.custom) {
    if (!pwState.name || /[^\w-]/.test(pwState.name)) {
      setFieldError(pwState.elName, true);
      pwState.elName && pwState.elName.focus();
      return showWarn("供应商标识只能包含字母、数字、下划线与连字符。");
    }
    if (!/^https?:\/\//.test(pwState.baseUrl)) {
      setFieldError(pwState.elBaseUrl, true);
      pwState.elBaseUrl && pwState.elBaseUrl.focus();
      return showWarn("Base URL 需以 http:// 或 https:// 开头。");
    }
    if (!pwState.modelId) {
      setFieldError(pwState.elModelId, true);
      pwState.elModelId && pwState.elModelId.focus();
      return showWarn("请填写模型 ID。");
    }
  }
  if (!pwState.key) {
    setFieldError(pwState.elKey, true);
    pwState.elKey && pwState.elKey.focus();
    return showWarn("请先粘贴 API key。");
  }
  btn.disabled = true;
  const oldText = btn.textContent;
  btn.textContent = "保存中…";
  try {
    if (pwState.custom) {
      const def = {
        id: pwState.modelId, name: pwState.modelId, api: pwState.apiType,
        provider: pwState.name, baseUrl: pwState.baseUrl,
        contextWindow: parseInt(pwState.ctx, 10) || 128000,
        maxTokens: parseInt(pwState.max, 10) || 8192,
        input: pwState.vision ? ["text", "image"] : ["text"],
        reasoning: pwState.reasoning,
      };
      const r = await api("/api/config/models", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(def),
      });
      if (!r.ok) throw new Error((await r.json()).error || "保存模型失败");
      pwState.modelSpec = pwState.name + "/" + pwState.modelId;
      settingsModelProvider = pwState.name; // 保存后模型 tab 聚焦新供应商
    }
    const provider = pwState.custom ? pwState.name : pwState.provider.id;
    const ar = await api("/api/config/auth", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ provider, key: pwState.key }),
    });
    if (!ar.ok) throw new Error((await ar.json()).error || "保存密钥失败");
    pwState.step = 3;
    renderProviderWizard();
    loadSettingsModels();
    loadModels();
    fetchStatus();
    setStatusText("供应商已启用：" + provider);
  } catch (e) {
    showWarn("保存失败：" + (e.message || e));
    btn.disabled = false;
    btn.textContent = oldText;
  }
}

// renderPwDone 第③步：结果摘要 + 可选设为默认模型（从新可用模型里选）
function renderPwDone(pane) {
  const name = pwState.custom ? pwState.name : (pwState.provider.name || pwState.provider.id);
  const ok = document.createElement("p");
  ok.textContent = "✅ 供应商已启用：" + name;
  pane.appendChild(ok);
  const sub = document.createElement("p");
  sub.className = "muted setup-note";
  sub.textContent = pwState.custom
    ? "模型已写入 models.json，密钥已存入 auth.json，即刻可用。"
    : "密钥已保存；目录内置模型即刻可用，无需单独添加。可在「密钥」页随时管理。";
  pane.appendChild(sub);
  // 可选：设为默认模型
  const row = document.createElement("div");
  row.className = "pw-default-row";
  const label = document.createElement("span");
  label.textContent = "设为默认模型（可选）";
  row.appendChild(label);
  const sel = createSelect({ placeholder: "选择模型…", searchable: true });
  loadAllModelsCatalog()
    .then((models) => {
      const prov = pwState.custom ? pwState.name : pwState.provider.id;
      const opts = models
        .filter((m) => m.available !== false && m.provider === prov)
        .map((m) => [m.spec, m.spec]);
      sel.setOptions(opts);
      if (pwState.modelSpec && opts.some((o) => o[0] === pwState.modelSpec)) sel.value = pwState.modelSpec;
    })
    .catch(() => {});
  row.appendChild(sel);
  pane.appendChild(row);
  const actions = document.createElement("div");
  actions.className = "modal-actions";
  const done = document.createElement("button");
  done.type = "button";
  done.textContent = "完成";
  done.addEventListener("click", closeProviderWizard);
  const apply = document.createElement("button");
  apply.type = "button";
  apply.className = "primary";
  apply.textContent = "设为默认并完成";
  apply.addEventListener("click", async () => {
    if (!sel.value) return;
    try {
      await applyDefaultModel(sel.value, true);
      loadSettingsModels(); // 默认模型条即时回显，不等下次渲染
      closeProviderWizard();
    } catch (e) {
      setStatusText(String(e.message || e), true);
    }
  });
  actions.append(done, apply);
  pane.appendChild(actions);
}

/* ---------------- 首跑配置向导与密钥管理 ---------------- */

// checkSetup 首跑配置检测：就绪与否从真实状态推导（setup 节由后端计算，无
// 哨兵文件）。!hasUsableModel → 四步向导（S1）；有模型没默认模型 → 一步式
// 横幅（S2，可关）。会话里已有配置时不打扰。
function checkSetup() {
  api("/api/config", { credentials: "same-origin" })
    .then((r) => (r.ok ? r.json() : null))
    .then((cfg) => {
      if (!cfg || !cfg.setup || cfg.setup.ready) return;
      if (!cfg.setup.hasUsableModel) openSetupWizard(cfg);
      else if (!cfg.setup.hasDefaultModel) openDefaultModelBanner();
    })
    .catch(() => {});
}

// 向导状态机：step 1 选服务商 → 2 粘 key（自定义路径含 baseUrl/模型 id）→
// 3 选默认模型 → 4 写入（四个既有 API 串联，后端零新增写路径）
const wizardState = { step: 1, provider: null, custom: false, key: "", modelSpec: "", baseUrl: "", modelId: "", apiType: "openai-completions", cfg: null };

function openSetupWizard(cfg) {
  wizardState.step = 1;
  wizardState.cfg = cfg;
  wizardState.provider = null;
  wizardState.custom = false;
  wizardState.key = "";
  wizardState.modelSpec = "";
  wizardState.baseUrl = "";
  wizardState.modelId = "";
  wizardState.apiType = "openai-completions";
  renderWizard();
  $("#setup").classList.remove("hidden");
}

function closeSetup() {
  $("#setup").classList.add("hidden");
  $("#setup").textContent = "";
}

// loadProvidersCatalog 内置 provider 目录（含密钥就绪态与环境变量名）；
// 最近一次快照同时留在 providersCatalogCache 供模型表单校验/预填复用
let providersCatalogCache = [];
function loadProvidersCatalog() {
  return api("/api/config/providers", { credentials: "same-origin" })
    .then((r) => (r.ok ? r.json() : { providers: [] }))
    .then((j) => {
      providersCatalogCache = j.providers || [];
      return providersCatalogCache;
    });
}

// loadAllModelsCatalog 全模型目录（?all=1，向导选默认模型用）
function loadAllModelsCatalog() {
  return api("/api/models?all=1", { credentials: "same-origin" })
    .then((r) => (r.ok ? r.json() : { models: [] }))
    .then((j) => j.models || []);
}

function renderWizard() {
  const box = $("#setup");
  box.textContent = "";
  const card = document.createElement("div");
  card.className = "setup-card";
  const head = document.createElement("div");
  head.className = "setup-head";
  const title = document.createElement("h3");
  title.textContent = "欢迎使用 doge";
  head.appendChild(title);
  const skip = document.createElement("button");
  skip.className = "ghost-btn";
  skip.textContent = "稍后再配";
  skip.title = "跳过向导：可用环境变量 / 本地端点，或在设置 → 密钥里随时配置";
  skip.addEventListener("click", closeSetup);
  head.appendChild(skip);
  card.appendChild(head);
  const body = document.createElement("div");
  body.className = "setup-body";
  card.appendChild(body);
  box.appendChild(card);
  if (wizardState.step === 1) renderWizardProviders(body);
  else if (wizardState.step === 2) renderWizardKey(body);
  else if (wizardState.step === 3) renderWizardModel(body);
  else renderWizardDone(body);
}

// renderWizardProviders 第①步：内置 provider 宫格 + 自定义 OpenAI 兼容服务
function renderWizardProviders(body) {
  const step = wizardStepBar(1);
  body.appendChild(step);
  const hint = document.createElement("p");
  hint.className = "muted";
  hint.textContent = "选择模型服务商，三步完成配置即可开始对话。";
  body.appendChild(hint);
  const grid = document.createElement("div");
  grid.className = "setup-providers";
  const loading = document.createElement("div");
  loading.className = "muted";
  loading.textContent = "加载中…";
  grid.appendChild(loading);
  body.appendChild(grid);
  loadProvidersCatalog().then((providers) => {
    grid.textContent = "";
    // 有 key 的排前面且默认选中（用户已备好钥匙的服务商优先）
    const sorted = providers.slice().sort((a, b) => (b.keyConfigured ? 1 : 0) - (a.keyConfigured ? 1 : 0));
    for (const p of sorted) {
      if (p.id === "local" || p.builtin === false) continue; // 首跑向导只列内置厂商
      const btn = document.createElement("button");
      btn.className = "setup-provider";
      if (p.keyConfigured) {
        const ok = document.createElement("span");
        ok.className = "menu-badge";
        ok.textContent = "已配密钥";
        btn.appendChild(ok);
      }
      const name = document.createElement("span");
      name.textContent = p.name || p.id;
      btn.appendChild(name);
      btn.addEventListener("click", () => {
        wizardState.provider = p;
        wizardState.custom = false;
        wizardState.step = 2;
        renderWizard();
      });
      grid.appendChild(btn);
    }
    const custom = document.createElement("button");
    custom.className = "setup-provider setup-provider-custom";
    custom.textContent = "自定义 OpenAI 兼容服务";
    custom.title = "聚合站/自建网关：baseUrl + key + 模型 id 一次配完";
    custom.addEventListener("click", () => {
      wizardState.custom = true;
      wizardState.provider = null;
      wizardState.step = 2;
      renderWizard();
    });
    grid.appendChild(custom);
  });
}

// renderWizardKey 第②步：粘 API key（自定义路径附 baseUrl 与模型 id）
function renderWizardKey(body) {
  body.appendChild(wizardStepBar(2));
  const p = wizardState.provider;
  const name = wizardState.custom ? "自定义 OpenAI 兼容服务" : (p && (p.name || p.id)) || "";
  const label = document.createElement("p");
  label.textContent = wizardState.custom ? "配置自定义服务" : "粘贴 " + name + " 的 API key";
  body.appendChild(label);

  const form = document.createElement("div");
  form.className = "setup-form";
  if (wizardState.custom) {
    form.appendChild(setupField("Base URL", "https://api.example.com/v1", (v) => (wizardState.baseUrl = v)));
    form.appendChild(setupField("模型 ID", "如 deepseek-v4", (v) => (wizardState.modelId = v)));
    const row = document.createElement("label");
    row.className = "setup-field";
    const span = document.createElement("span");
    span.textContent = "API 格式";
    const sel = createSelect({
      options: [
        ["openai-completions", "Chat Completions"],
        ["openai-responses", "OpenAI Responses"],
        ["anthropic-messages", "Anthropic Messages"],
      ],
      value: wizardState.apiType,
      searchable: false,
    });
    sel.addEventListener("change", () => (wizardState.apiType = sel.value));
    row.appendChild(span);
    row.appendChild(sel);
    form.appendChild(row);
  }
  const keyField = document.createElement("label");
  keyField.className = "setup-field";
  const keySpan = document.createElement("span");
  keySpan.textContent = "API key";
  const keyInput = document.createElement("input");
  keyInput.type = "password";
  keyInput.placeholder = "sk-…";
  keyInput.autocomplete = "off";
  keyInput.addEventListener("input", () => (wizardState.key = keyInput.value.trim()));
  keyField.appendChild(keySpan);
  keyField.appendChild(keyInput);
  form.appendChild(keyField);
  body.appendChild(form);

  const note = document.createElement("p");
  note.className = "muted setup-note";
  const authPath = (wizardState.cfg && wizardState.cfg.paths && wizardState.cfg.paths.auth) || "~/.doge/agent/auth.json";
  if (wizardState.custom) {
    note.textContent = "key 存入 " + authPath + "（0600，仅本机）；模型写入 models.json。";
  } else {
    const envs = (p && p.envKeys) || [];
    note.textContent = "key 存入 " + authPath + "（0600，仅本机）" + (envs.length ? "；也可改用环境变量 " + envs.join(" / ") : "");
  }
  body.appendChild(note);
  body.appendChild(wizardNav("下一步", () => {
    if (wizardState.custom) {
      if (!wizardState.baseUrl || !wizardState.modelId) {
        note.textContent = "自定义服务需要填写 Base URL 与模型 ID。";
        return;
      }
    }
    if (!wizardState.key) {
      note.textContent = "请先粘贴 API key（或返回上一步）。";
      return;
    }
    wizardState.step = 3;
    renderWizard();
  }, true));
}

// renderWizardModel 第③步：该 provider 的模型单选（自定义路径自动选中刚配的模型）
function renderWizardModel(body) {
  body.appendChild(wizardStepBar(3));
  const loading = document.createElement("div");
  loading.className = "muted";
  loading.textContent = "加载模型目录…";
  body.appendChild(loading);
  loadAllModelsCatalog().then((models) => {
    body.textContent = "";
    body.appendChild(wizardStepBar(3));
    let candidates;
    if (wizardState.custom) {
      // 刚配的自定义模型第④步才写入目录，这里直接以输入值作候选
      candidates = models.filter((m) => m.id === wizardState.modelId);
      if (!candidates.length) {
        candidates = [{ spec: "custom/" + wizardState.modelId, id: wizardState.modelId, name: wizardState.modelId, provider: "custom", api: wizardState.apiType }];
      }
    } else {
      candidates = models.filter((m) => m.provider === wizardState.provider.id);
    }
    if (!candidates.length) {
      const none = document.createElement("p");
      none.className = "muted";
      none.textContent = "该服务商暂无内置模型，可稍后在设置 → 模型里添加。";
      body.appendChild(none);
    }
    const list = document.createElement("div");
    list.className = "setup-models";
    for (const m of candidates) {
      const item = document.createElement("button");
      item.className = "setup-model" + (wizardState.modelSpec === m.spec ? " current" : "");
      const name = document.createElement("span");
      name.textContent = m.id + (m.name && m.name !== m.id ? " · " + m.name : "");
      item.appendChild(name);
      if (m.available === false) {
        const b = document.createElement("span");
        b.className = "menu-badge";
        b.textContent = "未配置密钥";
        item.appendChild(b);
      }
      item.addEventListener("click", () => {
        wizardState.modelSpec = m.spec;
        renderWizard();
      });
      list.appendChild(item);
    }
    body.appendChild(list);
    body.appendChild(wizardNav("完成配置", applyWizard, wizardState.modelSpec !== ""));
  });
}

// applyWizard 第④步：写入 auth（自定义路径先写模型）→ 默认模型双写（settings
// 管下次启动 + /api/model 管当前会话）→ 关闭向导刷新模型列表
async function applyWizard() {
  const w = wizardState;
  try {
    if (w.custom) {
      const modelDef = {
        id: w.modelId, name: w.modelId, api: w.apiType,
        provider: "custom", baseUrl: w.baseUrl,
        contextWindow: 128000, maxTokens: 8192, input: ["text"],
      };
      const r = await api("/api/config/models", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(modelDef),
      });
      if (!r.ok) throw new Error("保存模型失败");
      w.modelSpec = "custom/" + w.modelId;
    }
    const provider = w.custom ? "custom" : w.provider.id;
    const ar = await api("/api/config/auth", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ provider, key: w.key }),
    });
    if (!ar.ok) throw new Error("保存密钥失败");
    if (w.modelSpec) {
      await applyDefaultModel(w.modelSpec, false);
      await api("/api/model", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ spec: w.modelSpec }),
      }).catch(() => {});
    }
    w.step = 4;
    renderWizard();
    loadModels();
    fetchStatus();
  } catch (e) {
    setStatusText("配置失败：" + (e.message || e), true);
  }
}

// renderWizardDone 第④步结果卡
function renderWizardDone(body) {
  body.appendChild(wizardStepBar(4));
  const ok = document.createElement("p");
  ok.textContent = "配置完成，模型已就绪。";
  body.appendChild(ok);
  const spec = document.createElement("p");
  spec.className = "muted";
  spec.textContent = wizardState.modelSpec ? "默认模型：" + wizardState.modelSpec : "（未选默认模型，可稍后在设置 → 模型里选）";
  body.appendChild(spec);
  const done = document.createElement("button");
  done.className = "primary";
  done.textContent = "开始使用";
  done.addEventListener("click", closeSetup);
  body.appendChild(done);
}

// openDefaultModelBanner S2 一步式横幅：有可用模型但没设默认模型
function openDefaultModelBanner() {
  const box = $("#setup");
  box.textContent = "";
  const bar = document.createElement("div");
  bar.className = "setup-banner";
  const text = document.createElement("span");
  text.textContent = "选一个默认模型，新会话将默认使用它";
  bar.appendChild(text);
  const sel = createSelect({ placeholder: "选择模型…" });
  const fill = () => {
    loadAllModelsCatalog().then((models) => {
      sel.setOptions(models.filter((m) => m.available !== false).map((m) => m.spec));
    });
  };
  fill();
  bar.appendChild(sel);
  const apply = document.createElement("button");
  apply.className = "primary";
  apply.textContent = "设为默认";
  apply.addEventListener("click", async () => {
    if (!sel.value) return;
    applyDefaultModel(sel.value, true).then(closeSetup).catch((e) => setStatusText(String(e.message || e), true));
  });
  bar.appendChild(apply);
  const close = document.createElement("button");
  close.className = "ghost-btn";
  close.textContent = "✕";
  close.title = "跳过，稍后在设置 → 模型里配置";
  close.addEventListener("click", closeSetup);
  bar.appendChild(close);
  box.appendChild(bar);
  box.classList.remove("hidden");
}

// applyDefaultModel 默认模型双写：settings（下次启动）+ /api/model（当前
// 会话立即切换），零重启零等待
async function applyDefaultModel(spec, switchCurrent) {
  const sr = await api("/api/config/settings", { credentials: "same-origin" });
  if (!sr.ok) throw new Error("读取设置失败");
  const doc = await sr.json();
  const settings = doc.settings || {};
  const idx = spec.indexOf("/");
  settings.defaultProvider = spec.slice(0, idx);
  settings.defaultModel = spec.slice(idx + 1);
  const pr = await api("/api/config/settings", {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(settings),
  });
  if (!pr.ok) throw new Error("保存设置失败");
  if (switchCurrent) {
    const mr = await api("/api/model", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ spec }),
    });
    if (mr.ok) {
      state.modelSpec = spec;
      updateModelBtn();
    }
  }
  setStatusText("默认模型已保存（下次启动生效）" + (switchCurrent ? "，当前会话已切换" : ""));
}

// wizardStepBar 步骤指示条
function wizardStepBar(cur) {
  const bar = document.createElement("div");
  bar.className = "setup-steps";
  for (const [i, label] of ["选服务商", "粘贴 API key", "选默认模型", "完成"].entries()) {
    const s = document.createElement("span");
    s.className = "setup-step" + (i + 1 === cur ? " current" : "") + (i + 1 < cur ? " done" : "");
    s.textContent = i + 1 + ". " + label;
    bar.appendChild(s);
  }
  return bar;
}

// wizardNav 向导底部按钮行（返回/主按钮）
function wizardNav(primaryText, onPrimary, enabled) {
  const row = document.createElement("div");
  row.className = "setup-nav";
  const back = document.createElement("button");
  back.textContent = "上一步";
  back.addEventListener("click", () => {
    wizardState.step--;
    renderWizard();
  });
  row.appendChild(back);
  const next = document.createElement("button");
  next.className = "primary";
  next.textContent = primaryText;
  if (!enabled) next.disabled = true;
  next.addEventListener("click", onPrimary);
  row.appendChild(next);
  return row;
}

// setupField 单行输入字段
function setupField(labelText, placeholder, onInput) {
  const field = document.createElement("label");
  field.className = "setup-field";
  const span = document.createElement("span");
  span.textContent = labelText;
  const input = document.createElement("input");
  input.placeholder = placeholder;
  input.spellcheck = false;
  input.addEventListener("input", () => onInput(input.value.trim()));
  field.appendChild(span);
  field.appendChild(input);
  return field;
}

// loadSettingsKeys 密钥 tab：provider 行（名称 + baseUrl + 打码 key + 更新/
// 删除 + 可用模型数徽标）+ 添加密钥
/* ---------------- 顾问（advisor）设置与用量 ---------------- */
// 完整配置在 settings.json 的 advisor 节（GET/PUT /api/config/settings 全文档
// 往返，保存后需要重启生效）；运行状态与用量摘要来自 /api/status 的 advisor 视图
function loadSettingsAdvisor() {
  const body = $("#settings-body");
  const tab = state.settingsTab;
  body.textContent = "";
  const loading = document.createElement("div");
  loading.className = "loading-line";
  loading.textContent = "加载中…";
  body.appendChild(loading);
  api("/api/config/settings", { credentials: "same-origin" })
    .then((r) => (r.ok ? r.json() : { settings: {} }))
    .then((j) => {
      if (state.settingsTab !== tab) return;
      renderSettingsAdvisor((j.settings && j.settings.advisor) || null, j.settings || {});
    })
    .catch((e) => {
      if (state.settingsTab !== tab) return;
      body.textContent = "加载顾问设置失败：" + (e.message || e);
    });
}

// fillAdvisorStats 填充顾问用量摘要（设置页与状态轮询共用；顾问用量独立统计，
// 不与主模型混算）
function fillAdvisorStats(box, adv) {
  box.textContent = "";
  if (adv && adv.enabled) {
    const line1 = document.createElement("div");
    line1.className = "advisor-stats-head";
    line1.textContent = "顾问用量（本会话：" + (adv.mode === "periodic" ? "定期审阅" : "按需咨询") + "）";
    box.appendChild(line1);
    const s = adv.stats || {};
    const line2 = document.createElement("div");
    line2.className = "advisor-stats-line";
    line2.textContent = "次数 " + (s.calls || 0) + " · 输入(不含缓存) " + fmtTokens(s.inputFresh || 0) + " · 输出 " + fmtTokens(s.output || 0) + " · 缓存命中 " + fmtTokens(s.cacheRead || 0) + (s.cost ? " · " + (Math.round(s.cost * 10000) / 10000) : "");
    box.appendChild(line2);
    return;
  }
  const off = document.createElement("div");
  off.className = "advisor-stats-line";
  off.textContent = "顾问未启用（本进程未配置顾问模型）——保存后重启生效。";
  box.appendChild(off);
}

function renderSettingsAdvisor(cfg, fullSettings) {
  const body = $("#settings-body");
  body.textContent = "";
  cfg = cfg || {};
  const wrap = document.createElement("div");
  wrap.className = "keys-panel";

  const title = document.createElement("div");
  title.className = "mesh-section-title";
  title.textContent = "顾问模式（第二模型把关）";
  wrap.appendChild(title);

  const desc = document.createElement("p");
  desc.className = "muted setup-note";
  desc.textContent = "主模型干活、顾问模型把关：按需咨询（挂载 advisor() 工具由主模型自决）或定期审阅（按 loop 计数周期评审 + 回复前终审）。留空模型 = 不启用。";
  wrap.appendChild(desc);

  // 计费与合规提示（开启即视为接受，必须可见）
  const warn = document.createElement("p");
  warn.className = "muted setup-note advisor-billing-note";
  warn.textContent = "⚠ 计费提示：每次咨询都会把完整对话（含工具结果与图片）发给顾问模型供应商并按其计费。";
  wrap.appendChild(warn);

  const field = (labelText, input) => {
    const row = document.createElement("label");
    row.className = "advisor-field";
    const lab = document.createElement("span");
    lab.className = "advisor-field-label";
    lab.textContent = labelText;
    row.appendChild(lab);
    row.appendChild(input);
    return row;
  };
  const textInput = (value, placeholder) => {
    const i = document.createElement("input");
    i.type = "text";
    i.value = value || "";
    i.placeholder = placeholder || "";
    return i;
  };
  const numInput = (value, min) => {
    const i = document.createElement("input");
    i.type = "number";
    i.value = value || "";
    i.min = min == null ? 0 : min;
    return i;
  };
  const select = (value, options) =>
    createSelect({ options: options.map((o) => [o.v, o.t]), value: value || options[0].v });

  const modelIn = textInput(cfg.model, "provider/model[:thinking]，如 openai/gpt-5.2:medium");
  wrap.appendChild(field("顾问模型", modelIn));

  const modeSel = select(cfg.mode || "on-demand", [
    { v: "on-demand", t: "按需咨询（默认：挂载 advisor() 工具，主模型自决）" },
    { v: "periodic", t: "定期审阅（隐藏工具，按 loop 计数周期评审 + 终审）" },
  ]);
  wrap.appendChild(field("介入方式", modeSel));

  const formSel = select(cfg.form || "evidence", [
    { v: "evidence", t: "快照 + 证据包（默认：转录 + 会话文件派生的改动台账）" },
    { v: "snapshot", t: "快照（① 最省：只看转录）" },
    { v: "verifiable", t: "可查证（③ 只读工具自查工作区，步数/token 双闸封顶）" },
  ]);
  wrap.appendChild(field("顾问形态", formSel));

  const grid = document.createElement("div");
  grid.className = "advisor-grid";
  const everyN = numInput(cfg.everyNLoops);
  const segment = numInput(cfg.segmentSize);
  const maxSteps = numInput(cfg.maxSteps);
  const timeout = numInput(cfg.timeoutSeconds);
  const maxTokens = numInput(cfg.maxTokens);
  grid.appendChild(field("每 N 个 loop 审一次（定期，0=5）", everyN));
  grid.appendChild(field("分段兜底动作数（定期，0=10）", segment));
  grid.appendChild(field("可查证步数闸（0=8）", maxSteps));
  grid.appendChild(field("单次上限秒数（0=300）", timeout));
  grid.appendChild(field("输出 token 上限（0=自动）", maxTokens));
  wrap.appendChild(grid);

  const evRow = document.createElement("label");
  evRow.className = "advisor-field advisor-check";
  const ev = document.createElement("input");
  ev.type = "checkbox";
  ev.checked = cfg.evidence !== false;
  evRow.appendChild(ev);
  const evLab = document.createElement("span");
  evLab.textContent = "附带证据包（改动台账 + 最近命令输出；快照形态下无效）";
  evRow.appendChild(evLab);
  wrap.appendChild(evRow);

  // 用量摘要（来自 /api/status 的 advisor 视图；顾问用量独立统计，不与主模型混算）
  const statsBox = document.createElement("div");
  statsBox.className = "advisor-stats";
  fillAdvisorStats(statsBox, state.advisorView || null);
  wrap.appendChild(statsBox);

  const save = document.createElement("button");
  save.className = "primary";
  save.textContent = "保存顾问设置";
  save.addEventListener("click", () => {
    const next = JSON.parse(JSON.stringify(fullSettings));
    const model = modelIn.value.trim();
    if (!model) {
      delete next.advisor; // 留空 = 关闭顾问
    } else {
      next.advisor = { model };
      if (modeSel.value !== "on-demand") next.advisor.mode = modeSel.value;
      if (formSel.value !== "evidence") next.advisor.form = formSel.value;
      if (parseInt(everyN.value, 10) > 0) next.advisor.everyNLoops = parseInt(everyN.value, 10);
      if (parseInt(segment.value, 10) > 0) next.advisor.segmentSize = parseInt(segment.value, 10);
      if (parseInt(maxSteps.value, 10) > 0) next.advisor.maxSteps = parseInt(maxSteps.value, 10);
      if (parseInt(timeout.value, 10) > 0) next.advisor.timeoutSeconds = parseInt(timeout.value, 10);
      if (parseInt(maxTokens.value, 10) > 0) next.advisor.maxTokens = parseInt(maxTokens.value, 10);
      if (!ev.checked) next.advisor.evidence = false;
    }
    save.disabled = true;
    api("/api/config/settings", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      credentials: "same-origin",
      body: JSON.stringify(next),
    })
      .then((r) => (r.ok ? r.json() : Promise.reject(new Error("保存失败"))))
      .then(() => setStatusText("顾问设置已保存，重启 doge 后生效"))
      .catch((e) => setStatusText(e.message || "保存失败", true))
      .finally(() => (save.disabled = false));
  });
  wrap.appendChild(save);

  const note = document.createElement("p");
  note.className = "muted setup-note";
  note.textContent = "顾问看的是转录不是工作区（可查证形态可用只读工具弥补一部分）；顾问不能替代测试与人工验收；工具空转由循环护栏负责。";
  wrap.appendChild(note);
  body.appendChild(wrap);
}

function fmtTokens(n) {
  if (n >= 1e6) return (Math.round(n / 1e5) / 10) + "M";
  if (n >= 1000) return (Math.round(n / 100) / 10) + "k";
  return String(n || 0);
}

function loadSettingsKeys() {
  const body = $("#settings-body");
  const tab = state.settingsTab;
  body.textContent = "";
  const loading = document.createElement("div");
  loading.className = "loading-line";
  loading.textContent = "加载中…";
  body.appendChild(loading);
  Promise.all([
    api("/api/config/auth", { credentials: "same-origin" }).then((r) => (r.ok ? r.json() : { providers: {} })),
    loadProvidersCatalog(),
    loadAllModelsCatalog(),
  ])
    .then(([auth, providers, models]) => {
      if (state.settingsTab !== tab) return;
      renderSettingsKeys(auth.providers || {}, providers, models);
    })
    .catch((e) => {
      if (state.settingsTab !== tab) return;
      body.textContent = "加载密钥失败：" + (e.message || e);
    });
}

// renderSettingsKeys 渲染密钥面板
function renderSettingsKeys(authProviders, providers, models) {
  const body = $("#settings-body");
  body.textContent = "";
  const wrap = document.createElement("div");
  wrap.className = "keys-panel";
  const head = document.createElement("div");
  head.className = "model-list-head";
  const title = document.createElement("div");
  title.className = "mesh-section-title";
  title.textContent = "服务商与密钥";
  head.appendChild(title);
  const add = document.createElement("button");
  add.className = "primary";
  add.textContent = "＋ 添加密钥";
  add.addEventListener("click", () => openKeyForm(wrap, providers, models, null));
  head.appendChild(add);
  wrap.appendChild(head);

  const availCount = {};
  for (const m of models) {
    if (m.available !== false) availCount[m.provider] = (availCount[m.provider] || 0) + 1;
  }
  // 内置目录顺序 + auth.json 里有但目录外的自定义 provider 追加
  const seen = new Set();
  const rows = [];
  for (const p of providers) {
    seen.add(p.id);
    rows.push(keyRow(p, authProviders[p.id], availCount[p.id] || 0, models, providers));
  }
  const extraIDs = Object.keys(authProviders).filter((id) => !seen.has(id)).sort();
  for (const id of extraIDs) {
    rows.push(keyRow({ id, name: id, requiresKey: true, envKeys: [] }, authProviders[id], availCount[id] || 0, models, providers));
  }
  if (!rows.length) {
    const empty = document.createElement("div");
    empty.className = "mesh-muted";
    empty.textContent = "尚未配置任何密钥。";
    wrap.appendChild(empty);
  }
  for (const r of rows) wrap.appendChild(r);
  const note = document.createElement("p");
  note.className = "muted setup-note";
  note.textContent = "密钥存入 auth.json（0600，仅本机），保存后立即热生效；显示仅保留末 4 位。";
  wrap.appendChild(note);
  body.appendChild(wrap);
}

// keyRow 单个 provider 行
function keyRow(p, authEntry, count, models, providers) {
  const row = document.createElement("div");
  row.className = "key-row";
  const info = document.createElement("div");
  info.className = "key-row-info";
  const nameLine = document.createElement("div");
  nameLine.className = "model-row-name";
  const name = document.createElement("span");
  name.textContent = p.name || p.id;
  nameLine.appendChild(name);
  const badges = document.createElement("span");
  badges.className = "menu-badges";
  const ready = !!authEntry || p.keyConfigured;
  badges.appendChild(menuBadge(ready ? "已配置" : "未配置"));
  if (count > 0) badges.appendChild(menuBadge(count + " 个可用模型"));
  nameLine.appendChild(badges);
  info.appendChild(nameLine);
  const sub = document.createElement("div");
  sub.className = "model-row-sub";
  const bits = [];
  if (p.baseUrl) bits.push(p.baseUrl);
  if (authEntry && authEntry.maskedKey) bits.push("key " + authEntry.maskedKey);
  if (!ready && (p.envKeys || []).length) bits.push("可用环境变量 " + p.envKeys.join(" / "));
  sub.textContent = bits.join(" · ");
  info.appendChild(sub);
  row.appendChild(info);

  const ops = document.createElement("div");
  ops.className = "model-row-ops";
  const edit = document.createElement("button");
  edit.textContent = authEntry ? "更新" : "添加";
  edit.addEventListener("click", () => openKeyForm(row.closest(".keys-panel"), providers, models, p));
  ops.appendChild(edit);
  const del = document.createElement("button");
  del.textContent = "删除";
  if (authEntry) {
    del.addEventListener("click", async () => {
      if (!(await confirmDialog("删除 " + (p.name || p.id) + " 的密钥？", { danger: true, confirmText: "删除" }))) return;
      del.disabled = true;
      api("/api/config/auth/" + encodeURIComponent(p.id), { method: "DELETE" })
        .then(async (r) => {
          if (!r.ok) throw new Error((await r.json()).error || "删除失败");
          setStatusText("已删除 " + p.id + " 的密钥");
          loadSettingsKeys();
          loadModels();
        })
        .catch((e) => {
          setStatusText(String(e.message || e), true);
          del.disabled = false;
        });
    });
  } else {
    del.disabled = true;
    del.title = "未配置密钥";
  }
  ops.appendChild(del);
  row.appendChild(ops);
  return row;
}

// openKeyForm 添加/更新密钥：选内置 provider 或输入自定义名 + 粘 key
function openKeyForm(panel, providers, models, preset) {
  document.querySelectorAll(".key-form").forEach((f) => f.remove());
  const form = document.createElement("div");
  form.className = "key-form";
  const provSel = createSelect({
    options: providers
      .map((p) => [p.id, (p.name || p.id) + (p.keyConfigured ? "（已配置）" : "")])
      .concat([["__custom__", "自定义 provider…"]]),
    value: preset ? preset.id : "",
  });
  const customName = document.createElement("input");
  customName.placeholder = "自定义 provider 标识（如 my-gateway）";
  customName.spellcheck = false;
  customName.classList.add("hidden");
  provSel.addEventListener("change", () => {
    customName.classList.toggle("hidden", provSel.value !== "__custom__");
  });
  const keyInput = document.createElement("input");
  keyInput.type = "password";
  keyInput.placeholder = "粘贴 API key";
  keyInput.autocomplete = "off";
  const actions = document.createElement("div");
  actions.className = "modal-actions";
  const cancel = document.createElement("button");
  cancel.textContent = "取消";
  cancel.addEventListener("click", () => form.remove());
  const save = document.createElement("button");
  save.className = "primary";
  save.textContent = "保存";
  save.addEventListener("click", () => {
    const provider = provSel.value === "__custom__" ? customName.value.trim() : provSel.value;
    const key = keyInput.value.trim();
    if (!provider) {
      setStatusText("请选择或输入 provider", true);
      return;
    }
    if (!key) {
      setStatusText("请粘贴 API key", true);
      return;
    }
    save.disabled = true;
    api("/api/config/auth", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ provider, key }),
    })
      .then(async (r) => {
        if (!r.ok) throw new Error((await r.json()).error || "保存失败");
        form.remove();
        setStatusText("密钥已保存并热生效：" + provider);
        loadSettingsKeys();
        loadModels();
      })
      .catch((e) => {
        setStatusText(String(e.message || e), true);
        save.disabled = false;
      });
  });
  actions.appendChild(cancel);
  actions.appendChild(save);
  form.appendChild(provSel);
  form.appendChild(customName);
  form.appendChild(keyInput);
  form.appendChild(actions);
  panel.appendChild(form);
  form.scrollIntoView({ block: "nearest" });
}

/* ---------------- 设置中心：定时任务面板 ---------------- */

// loadSettingsAuto 定时 tab：任务卡片（标题/调度/下次/最近结果/启停/立即运行）
// + 新建表单 + 历史展开
function loadSettingsAuto() {
  const body = $("#settings-body");
  const tab = state.settingsTab;
  body.textContent = "";
  const loading = document.createElement("div");
  loading.className = "loading-line";
  loading.textContent = "加载中…";
  body.appendChild(loading);
  api("/api/automations", { credentials: "same-origin" })
    .then(async (r) => {
      if (!r.ok) throw new Error((await r.json()).error || "加载失败");
      return r.json();
    })
    .then((j) => {
      if (state.settingsTab !== tab) return;
      renderSettingsAuto(j.automations || []);
    })
    .catch((e) => {
      if (state.settingsTab !== tab) return;
      body.textContent = "加载定时任务失败：" + (e.message || e);
    });
}

// describeAutoSchedule 调度中文描述
function describeAutoSchedule(sc) {
  if (!sc) return "";
  if (sc.kind === "delay") return (sc.delayMinutes || 0) + " 分钟后（一次性）";
  if (sc.kind === "cron") return "cron " + sc.cron;
  if (sc.kind === "interval") {
    const unit = { minute: "分钟", hour: "小时", day: "天", week: "周", month: "月" }[sc.intervalUnit] || sc.intervalUnit;
    let d = "每 " + (sc.interval || 1) + " " + unit;
    if (sc.at) d += " " + sc.at;
    if ((sc.weekdays || []).length) d += "（周" + sc.weekdays.join("/") + "）";
    if ((sc.monthDays || []).length) d += "（" + sc.monthDays.join("/") + " 日）";
    return d;
  }
  return "未知调度";
}

// fmtAutoTime Unix 秒的本地可读时刻
function fmtAutoTime(ts) {
  if (!ts) return "-";
  const d = new Date(ts * 1000);
  const p = (n) => String(n).padStart(2, "0");
  return p(d.getMonth() + 1) + "-" + p(d.getDate()) + " " + p(d.getHours()) + ":" + p(d.getMinutes());
}

// autoStatusBadge 状态徽标
function autoStatusBadge(a) {
  if (a.running) return menuBadge("运行中");
  const map = { active: "生效", paused: "已暂停", completed: "已完成", failed: "失败" };
  return menuBadge(map[a.status] || a.status);
}

// renderSettingsAuto 渲染面板
function renderSettingsAuto(cards) {
  const body = $("#settings-body");
  body.textContent = "";
  const wrap = document.createElement("div");
  wrap.className = "keys-panel";
  const head = document.createElement("div");
  head.className = "model-list-head";
  const title = document.createElement("div");
  title.className = "mesh-section-title";
  title.textContent = "定时任务" + (cards.length ? " (" + cards.length + ")" : "");
  head.appendChild(title);
  const add = document.createElement("button");
  add.className = "primary";
  add.textContent = "＋ 新建任务";
  add.addEventListener("click", () => openAutoForm(wrap, () => loadSettingsAuto()));
  head.appendChild(add);
  wrap.appendChild(head);

  if (!cards.length) {
    const empty = document.createElement("div");
    empty.className = "mesh-muted";
    empty.textContent = "暂无定时任务。可直接在对话里说「每 20 分钟提醒我喝水」让模型创建，或点右上新建。";
    wrap.appendChild(empty);
  }
  for (const c of cards) wrap.appendChild(autoCard(c, () => loadSettingsAuto()));
  const note = document.createElement("p");
  note.className = "muted setup-note";
  note.textContent = "任务在常驻的 doge 进程（本控制台/桌面端/TUI）里到点自动执行；所有进程退出后不触发，错过超 5 分钟的周期跳过不补跑。";
  wrap.appendChild(note);
  body.appendChild(wrap);
}

// autoCard 单张任务卡片
function autoCard(c, reload) {
  const card = document.createElement("div");
  card.className = "auto-card";
  const info = document.createElement("div");
  info.className = "key-row-info";
  const nameLine = document.createElement("div");
  nameLine.className = "model-row-name";
  const name = document.createElement("span");
  name.textContent = c.title || c.id;
  nameLine.appendChild(name);
  const badges = document.createElement("span");
  badges.className = "menu-badges";
  badges.appendChild(autoStatusBadge(c));
  if (c.schedule && c.schedule.kind === "delay") badges.appendChild(menuBadge("一次性"));
  if (c.maxRuns > 0) badges.appendChild(menuBadge("限 " + c.maxRuns + " 次"));
  if (c.retry) badges.appendChild(menuBadge("重试 " + c.retry.attempts + "/5"));
  nameLine.appendChild(badges);
  info.appendChild(nameLine);
  const sub = document.createElement("div");
  sub.className = "model-row-sub";
  const bits = [c.id, describeAutoSchedule(c.schedule), "下次 " + fmtAutoTime(c.nextRunAt), "已跑 " + (c.scheduledRunCount || 0) + " 次"];
  if (c.model) bits.push("模型 " + c.model);
  if (c.level && c.level !== "full") bits.push("工具级 " + c.level);
  sub.textContent = bits.join(" · ");
  sub.title = (c.cwd || "") + "\n" + (c.prompt || "");
  info.appendChild(sub);
  if (c.lastRun) {
    const last = document.createElement("div");
    last.className = "model-row-sub";
    const outcomeMap = { succeeded: "成功", failed: "失败", stopped: "中止", skipped: "跳过", running: "运行中" };
    last.textContent = "最近：" + (outcomeMap[c.lastRun.outcome] || c.lastRun.outcome) + " @ " + fmtAutoTime(c.lastRun.startedAt) +
      (c.lastRun.error ? " · " + c.lastRun.error : "");
    info.appendChild(last);
  }
  card.appendChild(info);

  const ops = document.createElement("div");
  ops.className = "model-row-ops";
  const run = document.createElement("button");
  run.textContent = "立即运行";
  run.title = "手动触发一次（不占调度节奏）";
  run.addEventListener("click", async () => {
    run.disabled = true;
    try {
      const r = await api("/api/automations/" + encodeURIComponent(c.id) + "/run", { method: "POST" });
      if (!r.ok) throw new Error((await r.json()).error || "触发失败");
      setStatusText("已触发 " + c.id + "（后台执行）");
      setTimeout(reload, 1500);
    } catch (e) {
      setStatusText(String(e.message || e), true);
      run.disabled = false;
    }
  });
  ops.appendChild(run);
  const toggle = document.createElement("button");
  const enabled = c.status === "active";
  toggle.textContent = enabled ? "暂停" : "恢复";
  toggle.addEventListener("click", async () => {
    toggle.disabled = true;
    try {
      const r = await api("/api/automations/" + encodeURIComponent(c.id) + "/" + (enabled ? "disable" : "enable"), { method: "POST" });
      if (!r.ok) throw new Error((await r.json()).error || "操作失败");
      reload();
    } catch (e) {
      setStatusText(String(e.message || e), true);
      toggle.disabled = false;
    }
  });
  ops.appendChild(toggle);
  const hist = document.createElement("button");
  hist.textContent = "历史";
  hist.addEventListener("click", () => toggleAutoHistory(card, c, hist));
  ops.appendChild(hist);
  const del = document.createElement("button");
  del.textContent = "删除";
  del.addEventListener("click", async () => {
    if (!(await confirmDialog("删除定时任务「" + (c.title || c.id) + "」？", { danger: true, confirmText: "删除" }))) return;
    del.disabled = true;
    api("/api/automations/" + encodeURIComponent(c.id), { method: "DELETE" })
      .then(async (r) => {
        if (!r.ok) throw new Error((await r.json()).error || "删除失败");
        reload();
      })
      .catch((e) => {
        setStatusText(String(e.message || e), true);
        del.disabled = false;
      });
  });
  ops.appendChild(del);
  card.appendChild(ops);
  return card;
}

// toggleAutoHistory 展开/收起单卡历史
async function toggleAutoHistory(card, c, btn) {
  const existing = card.querySelector(".auto-history");
  if (existing) {
    existing.remove();
    btn.textContent = "历史";
    return;
  }
  btn.textContent = "收起";
  const box = document.createElement("div");
  box.className = "auto-history";
  const loading = document.createElement("div");
  loading.className = "muted";
  loading.textContent = "加载中…";
  box.appendChild(loading);
  card.appendChild(box);
  try {
    const r = await api("/api/automations/" + encodeURIComponent(c.id) + "/runs?limit=10", { credentials: "same-origin" });
    if (!r.ok) throw new Error((await r.json()).error || "加载失败");
    const j = await r.json();
    box.textContent = "";
    const runs = j.runs || [];
    if (!runs.length) {
      const none = document.createElement("div");
      none.className = "muted";
      none.textContent = "暂无运行记录";
      box.appendChild(none);
      return;
    }
    const outcomeMap = { succeeded: "成功", failed: "失败", stopped: "中止", skipped: "跳过", running: "运行中" };
    for (const run of runs) {
      const row = document.createElement("div");
      row.className = "auto-run-row";
      const trigger = run.trigger === "manual" ? "手动" : "定时";
      row.textContent = fmtAutoTime(run.startedAt) + " · " + (outcomeMap[run.outcome] || run.outcome) + " · " + trigger +
        (run.error ? " · " + run.error : "");
      if (run.sessionId) row.title = "会话 " + run.sessionId;
      box.appendChild(row);
    }
  } catch (e) {
    box.textContent = "加载失败：" + (e.message || e);
  }
}

// openAutoForm 新建任务表单（调度类型切换参数区）
function openAutoForm(panel, onSaved) {
  document.querySelectorAll(".auto-form").forEach((f) => f.remove());
  const form = document.createElement("div");
  form.className = "auto-form";
  const field = (labelText, inputEl) => {
    const f = document.createElement("label");
    f.className = "setup-field";
    const span = document.createElement("span");
    span.textContent = labelText;
    f.appendChild(span);
    f.appendChild(inputEl);
    form.appendChild(f);
    return inputEl;
  };
  const titleInput = document.createElement("input");
  titleInput.placeholder = "每20分钟喝水提醒（保留时间短语）";
  field("标题", titleInput);
  const promptInput = document.createElement("textarea");
  promptInput.rows = 3;
  promptInput.placeholder = "自包含指令：无人值守的新会话执行，无当前对话上下文；路径/验收标准都要写全";
  field("Prompt", promptInput);

  // 调度参数区：类型切换显示对应输入
  const kindSel = createSelect({
    options: [
      ["interval", "固定间隔（每 N 分钟/小时/…）"],
      ["delay", "一次性延时（N 分钟后）"],
      ["cron", "cron（用户点名的墙钟时刻）"],
    ],
    searchable: false,
  });
  const kindRow = document.createElement("label");
  kindRow.className = "setup-field";
  const kindSpan = document.createElement("span");
  kindSpan.textContent = "调度";
  kindRow.appendChild(kindSpan);
  kindRow.appendChild(kindSel);
  form.appendChild(kindRow);

  const paramBox = document.createElement("div");
  paramBox.className = "auto-form-params";
  form.appendChild(paramBox);
  const fs = { kind: "interval" };
  const renderParams = () => {
    paramBox.textContent = "";
    if (fs.kind === "delay") {
      const inp = document.createElement("input");
      inp.type = "number";
      inp.min = 1;
      inp.placeholder = "30";
      paramBox.appendChild(wrapParam("延迟（分钟）", inp));
      fs.delayInput = inp;
    } else if (fs.kind === "interval") {
      const step = document.createElement("input");
      step.type = "number";
      step.min = 1;
      step.value = 20;
      const unit = createSelect({
        options: [["minute", "分钟"], ["hour", "小时"], ["day", "天"], ["week", "周"], ["month", "月"]],
        searchable: false,
      });
      const at = document.createElement("input");
      at.placeholder = "09:00（天/周/月级可选）";
      const row = document.createElement("div");
      row.className = "auto-form-inline";
      row.appendChild(wrapParam("每", step));
      row.appendChild(wrapParam("单位", unit));
      row.appendChild(wrapParam("时刻", at));
      paramBox.appendChild(row);
      fs.stepInput = step;
      fs.unitInput = unit;
      fs.atInput = at;
    } else {
      const inp = document.createElement("input");
      inp.placeholder = "0 9 * * 1（分 时 日 月 周，本地时区）";
      inp.spellcheck = false;
      paramBox.appendChild(wrapParam("cron 表达式", inp));
      fs.cronInput = inp;
    }
  };
  kindSel.addEventListener("change", () => {
    fs.kind = kindSel.value;
    renderParams();
  });
  renderParams();

  // 高级项（默认收起）
  const adv = document.createElement("details");
  adv.className = "auto-form-adv";
  const advSum = document.createElement("summary");
  advSum.textContent = "高级：目录 / 模型 / 工具级 / 次数上限";
  adv.appendChild(advSum);
  const cwdInput = document.createElement("input");
  cwdInput.placeholder = "默认当前目录";
  const modelSel = createSelect({ options: [["", "跟随全局默认模型"]], searchable: false });
  loadAllModelsCatalog().then((models) => {
    modelSel.setOptions(
      [["", "跟随全局默认模型"]].concat(models.filter((m) => m.available !== false).map((m) => m.spec)),
    );
  }).catch(() => {});
  const levelSel = createSelect({
    options: [["full", "full（全量工具）"], ["write", "write（无 bash）"], ["readonly", "readonly（只读）"]],
    searchable: false,
  });
  const maxRunsInput = document.createElement("input");
  maxRunsInput.type = "number";
  maxRunsInput.min = 0;
  maxRunsInput.placeholder = "0 = 无限";
  const advGrid = document.createElement("div");
  advGrid.className = "auto-form-grid";
  advGrid.appendChild(wrapParam("工作目录", cwdInput));
  advGrid.appendChild(wrapParam("模型", modelSel));
  advGrid.appendChild(wrapParam("工具级", levelSel));
  advGrid.appendChild(wrapParam("定时次数上限", maxRunsInput));
  adv.appendChild(advGrid);
  form.appendChild(adv);

  const actions = document.createElement("div");
  actions.className = "modal-actions";
  const cancel = document.createElement("button");
  cancel.textContent = "取消";
  cancel.addEventListener("click", () => form.remove());
  const save = document.createElement("button");
  save.className = "primary";
  save.textContent = "创建";
  save.addEventListener("click", async () => {
    const title = titleInput.value.trim();
    const prompt = promptInput.value.trim();
    if (!title || !prompt) {
      setStatusText("标题和 Prompt 不能为空", true);
      return;
    }
    const schedule = { kind: fs.kind };
    if (fs.kind === "delay") {
      schedule.delayMinutes = parseInt(fs.delayInput.value, 10) || 0;
    } else if (fs.kind === "interval") {
      schedule.intervalUnit = fs.unitInput.value;
      schedule.interval = parseInt(fs.stepInput.value, 10) || 0;
      const at = fs.atInput.value.trim();
      if (at) schedule.at = at;
    } else {
      schedule.cron = fs.cronInput.value.trim();
    }
    const reqBody = { title, prompt, schedule, level: levelSel.value };
    const cwd = cwdInput.value.trim();
    if (cwd) reqBody.cwd = cwd;
    const model = modelSel.value;
    if (model) reqBody.model = model;
    const maxRuns = parseInt(maxRunsInput.value, 10) || 0;
    if (maxRuns > 0) reqBody.maxRuns = maxRuns;
    save.disabled = true;
    try {
      const r = await api("/api/automations", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(reqBody),
      });
      if (!r.ok) throw new Error((await r.json()).error || "创建失败");
      form.remove();
      setStatusText("定时任务已创建：" + title);
      onSaved();
    } catch (e) {
      setStatusText(String(e.message || e), true);
      save.disabled = false;
    }
  });
  actions.appendChild(cancel);
  actions.appendChild(save);
  form.appendChild(actions);
  panel.appendChild(form);
  titleInput.focus();
}

// wrapParam 参数行的 label 包装
function wrapParam(labelText, inputEl) {
  const f = document.createElement("label");
  f.className = "setup-field";
  const span = document.createElement("span");
  span.textContent = labelText;
  f.appendChild(span);
  f.appendChild(inputEl);
  return f;
}

/* ---------------- markdown-lite ---------------- */
function escapeHtml(s) {
  return String(s)
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;")
    .replace(/'/g, "&#39;");
}

// ANSI_RE matches terminal escape sequences (SGR colors, cursor moves, OSC
// title, etc.). Bash output is captured with raw escapes; they must be
// stripped before display or they render as garbled control characters.
const ANSI_RE =
  /[\u001B\u009B][[\]()#;?]*(?:(?:(?:[a-zA-Z\d]*(?:;[-\da-zA-Z\d/#&.:=?%@~_]*)*)?\u0007)|(?:(?:\d{1,4}(?:;\d{0,4})*)?[\dA-PR-TZcf-nq-uy=><~]))/g;

function stripAnsi(s) {
  return String(s || "").replace(ANSI_RE, "");
}

function safeUrl(u) {
  const t = String(u).trim();
  return /^(https?:|#|\/)/i.test(t) ? t : "";
}

/* userTextHtml renders a plain user message: escaped, inline formatting,
   line breaks preserved. */
function userTextHtml(text) {
  const escaped = escapeHtml(String(text || "").replace(/\r\n/g, "\n"));
  return inline(escaped).replace(/\n/g, "<br>");
}

/* Minimal markdown renderer. All input is escaped before transformation, so
   the injected tags above are the only HTML produced. */
function mdToHtml(src, block = true) {
  const esc = escapeHtml(src);

  // Extract fenced code blocks first.
  const fences = [];
  let s = esc.replace(/```([^\n`]*)\n?([\s\S]*?)```/g, (_m, lang, code) => {
    const idx = fences.length;
    fences.push(lang + ":" + code);
    return "\u0001F" + idx + "\u0001";
  });

  const lines = s.split("\n");
  let html = "";
  let list = null; // "ul" | "ol" | null
  let para = "";

  const flushPara = () => {
    if (para) { html += "<p>" + inline(para.trim()) + "</p>"; para = ""; }
  };
  const closeList = () => {
    if (list) { html += "</" + list + ">"; list = null; }
  };
  const flushLine = (line) => {
    flushPara();
    closeList();
    if (line) html += line + "\n";
  };

  for (let i = 0; i < lines.length; i++) {
    const raw = lines[i];
    if (raw.startsWith("\u0001F")) {
      flushPara(); closeList();
      const idx = parseInt(raw.slice(2, -1), 10);
      const parts = fences[idx].split(":");
      const lang = parts[0], code = parts.slice(1).join(":");
      html += "<pre><code" + (lang ? ' data-lang="' + lang + '"' : "") + ">" + (code.replace(/^\n+|\n+$/g, "") || " ") + "</code></pre>\n";
      continue;
    }
    // GFM table: a row followed by a separator row starts a table block.
    if (isTableRow(raw) && i + 1 < lines.length && isTableSeparator(lines[i + 1])) {
      flushPara(); closeList();
      const t = renderTable(lines, i);
      html += t.html + "\n";
      i = t.nextIdx - 1;
      continue;
    }
    if (/^\s*$/.test(raw)) { flushPara(); closeList(); continue; }
    if (/^#{1,3}\s/.test(raw)) {
      flushLine("<h" + Math.min(3, raw.match(/^#+/)[0].length) + ">" +
        inline(raw.replace(/^#+\s*/, "")) + "</h" + Math.min(3, raw.match(/^#+/)[0].length) + ">");
      continue;
    }
    // Thematic break: a line of 3+ -, * or _ (GFM horizontal rule).
    if (/^\s{0,3}(?:-{3,}|\*{3,}|_{3,})\s*$/.test(raw)) {
      flushPara(); closeList();
      html += "<hr>\n";
      continue;
    }
    // 引用块：输入已先整体转义，行首 ">" 变成了 "&gt;"，必须按转义形态匹配；
    // 字面 "&gt; x" 会被再转义成 "&amp;gt;"，天然不会误判为引用
    if (/^&gt;\s?/.test(raw)) {
      flushPara(); closeList();
      html += "<blockquote>" + inline(raw.replace(/^&gt;\s?/, "")) + "</blockquote>\n";
      continue;
    }
    let m = raw.match(/^(\s*)([-*+])\s+(.*)$/);
    if (m && /^\s*$/.test(m[1])) {
      flushPara();
      if (list !== "ul") { closeList(); html += "<ul>\n"; list = "ul"; }
      html += "<li>" + inline(m[3]) + "</li>\n";
      continue;
    }
    m = raw.match(/^(\s*)(\d+)[.)]\s+(.*)$/);
    if (m && /^\s*$/.test(m[1])) {
      flushPara();
      if (list !== "ol") { closeList(); html += "<ol>\n"; list = "ol"; }
      html += "<li>" + inline(m[3]) + "</li>\n";
      continue;
    }
    para += (para ? " " : "") + raw;
  }
  flushPara();
  closeList();

  return block ? html : html.replace(/^<\/?p>\s*/g, "");
}

// isTableRow reports whether a line looks like a GFM table row (has |).
function isTableRow(line) {
  return line.includes("|");
}

// isTableSeparator reports whether every cell is a dash/colon alignment row.
function isTableSeparator(line) {
  const cells = tableCells(line);
  if (!cells.length) return false;
  return cells.every((c) => /^:?-+:?$/.test(c));
}

// tableCells splits a row into trimmed cells, tolerating missing edge pipes.
function tableCells(line) {
  let s = String(line).trim();
  if (s.startsWith("|")) s = s.slice(1);
  if (s.endsWith("|")) s = s.slice(0, -1);
  return s.split("|").map((c) => c.trim());
}

// renderTable consumes a GFM table starting at lines[i] (header row) and
// returns its HTML plus the index just past the last body row.
function renderTable(lines, i) {
  const align = (sepCell) => {
    if (sepCell.startsWith(":") && sepCell.endsWith(":")) return "center";
    if (sepCell.endsWith(":")) return "right";
    if (sepCell.startsWith(":")) return "left";
    return "";
  };
  const aligns = tableCells(lines[i + 1]).map(align);
  const cellTag = (tag, cell, a) => {
    const style = a ? ' style="text-align:' + a + '"' : "";
    return "<" + tag + style + ">" + inline(cell) + "</" + tag + ">";
  };

  const head = tableCells(lines[i]);
  let out = "<table>\n<thead>\n<tr>";
  head.forEach((c, j) => { out += cellTag("th", c, aligns[j]); });
  out += "</tr>\n</thead>\n<tbody>\n";

  let k = i + 2;
  for (; k < lines.length; k++) {
    const row = lines[k];
    if (!isTableRow(row) || /^\s*$/.test(row)) break;
    const cells = tableCells(row);
    out += "<tr>";
    for (let j = 0; j < cells.length; j++) {
      out += cellTag("td", cells[j], aligns[j]);
    }
    out += "</tr>\n";
  }
  out += "</tbody>\n</table>";
  return { html: out, nextIdx: k };
}

/* Inline formatting, applied to already-escaped text. */
function inline(s) {
  return s
    .replace(/`([^`]+)`/g, "<code>$1</code>")
    .replace(/\*\*([^*]+)\*\*/g, "<strong>$1</strong>")
    .replace(/(^|[^*])\*([^*]+)\*(?!\*)/g, "$1<em>$2</em>")
    .replace(/!\[([^\]]*)\]\(([^)]+)\)/g, (_m, alt, url) => {
      const u = safeUrl(url);
      return u ? `<img alt="${escapeHtml(alt)}" src="${u}">` : escapeHtml(alt);
    })
    .replace(/\[([^\]]+)\]\(([^)]+)\)/g, (_m, label, url) => {
      const u = safeUrl(url);
      const L = escapeHtml(label);
      return u ? `<a href="${u}" target="_blank" rel="noopener">${L}</a>` : L;
    });
}

// Stick-to-bottom scrolling: output follows the bottom only while the user
// is already there; scrolling up pauses following, returning to the bottom
// resumes it. The bottom test must run BEFORE the DOM mutation — checking
// afterwards would misread freshly appended content taller than the
// threshold as a deliberate scroll-up and silently stop following.
function nearBottom(el) {
  return el.scrollHeight - el.scrollTop - el.clientHeight < 80;
}

function followScroll(mut) {
  const m = $("#messages");
  const stick = nearBottom(m);
  mut();
  if (stick) m.scrollTop = m.scrollHeight;
}

document.addEventListener("DOMContentLoaded", init);

/* ==================== 桌面专属 UI（caps 门控，共享内核随包分发） ==================== */

/* ===== 转录分片加载（caps.paging：大转录防冻结，msgOffset/userOffset 见 state） ===== */

// 上滑到顶部自动加载更早消息（无需手动点按钮）
if (caps.paging) {
  $("#messages").addEventListener("scroll", () => {
    const m = $("#messages");
    if (m.scrollTop < 120 && state.msgOffset > 0 && !state.loadingEarlier) loadEarlier();
  });
}

function loadEarlier() {
  if (state.msgOffset <= 0 || state.loadingEarlier) return;
  state.loadingEarlier = true;
  setStatusText("正在加载更早消息…");
  const m = $("#messages");
  const prevHeight = m.scrollHeight;
  const prevTop = m.scrollTop;
  api("/api/session/messages?before=" + state.msgOffset + "&limit=30")
    .then((r) => r.json())
    .then((j) => {
      const got = j.messages || [];
      state.messages = got.concat(state.messages);
      state.msgOffset = typeof j.offset === "number" ? j.offset : state.msgOffset - got.length;
      // 窗口起点前移：优先用服务端给的 userOffset，缺席时按本批用户消息数递推
      // （服务端从不给则恒为 0，等同旧行为）
      if (typeof j.userOffset === "number") state.userOffset = j.userOffset;
      else state.userOffset = Math.max(0, state.userOffset - got.filter((msg) => msg.role === "user").length);
      renderAll();
      // 顶部补页：锚定用户当前阅读位置，不跳底不跳动
      m.scrollTop = m.scrollHeight - prevHeight + prevTop;
    })
    .catch((e) => setStatusText(String((e && e.message) || e), true))
    .finally(() => {
      state.loadingEarlier = false;
      if (!sbSticky) setStatusText("");
      // 锚定后仍贴着顶部（一批不够铺满一屏）则继续补
      if (m.scrollTop < 120 && state.msgOffset > 0) loadEarlier();
    });
}

/* ==================== ⛨ 权限策略 tab + Mesh 开关/权限（caps 门控） ==================== */

/* ---------- 卡片式表单构件 ---------- */

function dsec(title, sub) {
  const s = document.createElement("div");
  s.className = "dsec";
  const head = document.createElement("div");
  head.className = "dsec-head";
  const t = document.createElement("div");
  t.className = "dsec-title";
  t.textContent = title;
  head.appendChild(t);
  if (sub) {
    const u = document.createElement("div");
    u.className = "dsec-sub";
    u.textContent = sub;
    head.appendChild(u);
  }
  s.appendChild(head);
  return s;
}

function drow(label, sub, ctrl) {
  const r = document.createElement("div");
  r.className = "drow";
  const l = document.createElement("div");
  l.className = "drow-label";
  l.textContent = label;
  if (sub) {
    const u = document.createElement("div");
    u.className = "dsub";
    u.textContent = sub;
    l.appendChild(u);
  }
  const c = document.createElement("div");
  c.className = "drow-ctrl";
  c.appendChild(ctrl);
  r.append(l, c);
  return r;
}

function dswitch(checked) {
  const w = document.createElement("label");
  w.className = "dswitch";
  const inp = document.createElement("input");
  inp.type = "checkbox";
  inp.checked = !!checked;
  const knob = document.createElement("i");
  w.append(inp, knob);
  return { el: w, inp };
}

const permDecisionOpts = [
  ["", "缺省（allow）"],
  ["allow", "allow 放行"],
  ["ask", "ask 询问"],
  ["deny", "deny 拒绝"],
];
const autoDecisionOpts = [
  ["", "缺省（deny）"],
  ["allow", "allow"],
  ["deny", "deny"],
  ["llm", "llm（LLM 审批）"],
];

function permSelect(cur, opts) {
  return createSelect({ options: opts || permDecisionOpts, value: cur || "", searchable: false });
}

function permRuleRows(list, isBash) {
  const box = document.createElement("div");
  box.className = "drules";
  const rows = [];
  const addRow = (pattern, decision) => {
    const row = document.createElement("div");
    row.className = "drule-row";
    const pat = document.createElement("input");
    pat.value = pattern || "";
    pat.placeholder = isBash ? "命令 glob，如 git push*" : "tool 或 tool:path/glob";
    const dec = permSelect(decision);
    const del = document.createElement("button");
    del.textContent = "✕";
    del.title = "删除该规则";
    del.addEventListener("click", () => {
      rows.splice(rows.indexOf(row), 1);
      row.remove();
    });
    row.append(pat, dec, del);
    rows.push(row);
    box.insertBefore(row, add);
  };
  (list || []).forEach((r) => addRow(r.pattern, r.decision));
  const add = document.createElement("button");
  add.className = "drule-add";
  add.textContent = "＋ 添加规则";
  add.addEventListener("click", () => addRow("", "ask"));
  box.appendChild(add);
  return {
    el: box,
    collect() {
      const out = [];
      for (const row of rows) {
        const pat = row.querySelector("input");
        const dec = row.querySelector(".ui-select");
        if (pat && pat.value.trim()) out.push({ pattern: pat.value.trim(), decision: (dec && dec.value) || "" });
      }
      return out;
    },
  };
}

/* ---------- ⛨ 权限策略 ---------- */

async function loadSettingsPerm() {
  const body = $("#settings-body");
  body.textContent = "";
  const tab = state.settingsTab;
  let resp, models = [];
  try {
    [resp, models] = await Promise.all([
      api("/api/permissions").then((r) => r.json()),
      api("/api/models").then((r) => r.json()).then((j) => j.models || []),
    ]);
  } catch (e) {
    body.textContent = "加载权限策略失败：" + String(e.message || e);
    return;
  }
  if (state.settingsTab !== tab) return;
  const pol = resp.policy || {};
  const dp = pol.defaultPolicy || {};
  const sp = pol.special || {};
  const ad = pol.autoDecide || {};
  const llm = pol.llmApproval || {};

  body.appendChild(Object.assign(document.createElement("p"), {
    className: "dsec-note",
    textContent: "策略文件：" + (resp.path || "") + " · 保存即校验、备份并热重载，无需重启",
  }));

  // 默认策略 + 目录守卫
  const sec1 = dsec("默认策略", "无规则命中时的兜底决策；留空视为 allow");
  const selTools = permSelect(dp.tools);
  const selBash = permSelect(dp.bash);
  const selExt = permSelect(sp.externalDirectory);
  sec1.append(
    drow("工具", "所有工具调用的兜底", selTools),
    drow("bash", "所有 bash 命令的兜底", selBash),
    drow("工作目录之外的读写", "read/write/edit 目标在会话目录之外时", selExt),
  );
  body.appendChild(sec1);

  // 无人值守
  const sec2 = dsec("无人值守自动决策", "无人在场时按风险等级自动决策：allow / deny / llm");
  const adKeys = [
    ["readOnly", "只读工具"],
    ["projectLocal", "项目内写"],
    ["system", "系统操作"],
    ["network", "网络操作"],
    ["unknown", "未知风险"],
  ];
  const adSels = {};
  for (const [k, label] of adKeys) {
    adSels[k] = permSelect(ad[k], autoDecisionOpts);
    sec2.appendChild(drow(label, null, adSels[k]));
  }
  const llmSw = dswitch(llm.enabled);
  sec2.appendChild(drow("LLM 审批", "无人值守时用 LLM 审批 ask 决策", llmSw.el));
  const llmOpts = [["", "会话模型（默认）"]].concat(
    models.map((m) => [m.spec, m.name && m.name !== m.id ? m.name + " · " + m.spec : m.spec]),
  );
  if (llm.model && !llmOpts.some((o) => o[0] === llm.model)) llmOpts.push([llm.model, llm.model]);
  const llmModelSel = createSelect({ options: llmOpts, value: llm.model || "", searchable: false });
  sec2.appendChild(drow("审批模型", "无人值守 LLM 审批所用模型", llmModelSel));
  const humanOnly = document.createElement("textarea");
  humanOnly.className = "dtextarea";
  humanOnly.placeholder = "人工必问的命令模式，一行一个（如 rm -rf*）";
  humanOnly.value = (pol.humanOnly || []).join("\n");
  sec2.appendChild(drow("人工必问命令", "命中即拒绝 LLM 审批", humanOnly));
  body.appendChild(sec2);

  // 规则
  const sec3 = dsec("工具规则", "键为工具名或 tool:path/glob，值为决策；命中即生效");
  const toolRows = permRuleRows(
    Object.entries(pol.tools || {}).map(([pattern, decision]) => ({ pattern, decision })), false);
  sec3.appendChild(toolRows.el);
  body.appendChild(sec3);

  const sec4 = dsec("bash 规则", "命令 glob → 决策，长模式优先、短模式兜底");
  const bashRows = permRuleRows(pol.bash || [], true);
  sec4.appendChild(bashRows.el);
  body.appendChild(sec4);

  // 保存
  const save = document.createElement("button");
  save.className = "primary";
  save.textContent = "保存权限策略";
  save.addEventListener("click", async () => {
    const policy = { defaultPolicy: {}, special: {}, autoDecide: {}, llmApproval: {} };
    if (selTools.value) policy.defaultPolicy.tools = selTools.value;
    if (selBash.value) policy.defaultPolicy.bash = selBash.value;
    if (selExt.value) policy.special.externalDirectory = selExt.value;
    for (const [k] of adKeys) {
      if (adSels[k].value) policy.autoDecide[k] = adSels[k].value;
    }
    if (llmSw.inp.checked) policy.llmApproval.enabled = true;
    if (llmModelSel.value) policy.llmApproval.model = llmModelSel.value;
    const ho = humanOnly.value.split("\n").map((s) => s.trim()).filter(Boolean);
    if (ho.length) policy.humanOnly = ho;
    const tools = {};
    for (const r of toolRows.collect()) tools[r.pattern] = r.decision;
    if (Object.keys(tools).length) policy.tools = tools;
    const bash = bashRows.collect();
    if (bash.length) policy.bash = bash;
    save.disabled = true;
    try {
      const j = await api("/api/permissions", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(policy),
      }).then((r) => r.json());
      if (j.ok === false) throw new Error(j.error || "保存失败");
      setStatusText(j.reloaded === false ? "已保存（热重载失败：" + (j.error || "") + "）" : "已保存并热重载权限策略", j.reloaded === false);
    } catch (e) {
      setStatusText("保存失败：" + String(e.message || e), true);
    }
    save.disabled = false;
  });
  body.appendChild(save);
}

/* ---------- ◈ Mesh 运行开关 + 权限 ---------- */

async function openMeshDesktop() {
  const body = $("#settings-body");
  body.textContent = "";
  const tab = state.settingsTab;
  let running, cfgResp;
  try {
    [running, cfgResp] = await Promise.all([
      api("/api/mesh/running").then((r) => r.json()),
      api("/api/mesh/config").then((r) => r.json()),
    ]);
  } catch (e) {
    body.textContent = "加载 mesh 配置失败：" + String(e.message || e);
    return;
  }
  if (state.settingsTab !== tab) return;
  const cfg = cfgResp.config || {};

  // 运行开关
  const sec1 = dsec("运行开关", "mesh.json：" + (cfgResp.path || "") + " · 须先有 token（`doge mesh new` 生成）；停用后已注入工具保留到会话重建");
  const sw = dswitch(running.running);
  sw.inp.addEventListener("change", async () => {
    const on = sw.inp.checked;
    sw.inp.disabled = true;
    try {
      const r = await api(on ? "/api/mesh/start" : "/api/mesh/stop", { method: "POST" });
      if (!r.ok) throw new Error(((await r.json()) || {}).error || (on ? "启动失败" : "停止失败"));
      setStatusText(on ? "mesh 节点已启动" : "mesh 节点已停止");
    } catch (e) {
      sw.inp.checked = running.running; // 启停失败回弹到真实状态
      setStatusText("✗ " + String((e && e.message) || e), true);
    }
    sw.inp.disabled = false;
    openMeshDesktop(); // 重渲染反映运行态（节点卡/任务列表）
  });
  const togRow = drow(running.running ? "运行中" : "已停用", running.running ? "点击开关停用节点" : "点击开关启动节点（加入 mesh.json 网络）", sw.el);
  sec1.appendChild(togRow);
  body.appendChild(sec1);

  // 权限配置
  const sec2 = dsec("Mesh 权限", "远端节点在本节点上能做什么；保存后运行中的节点自动重启生效（token 留空保留现值）");
  const levelSel = permSelect(cfg.remoteTaskLevel, [
    ["", "缺省"],
    ["read", "read 只读"],
    ["write", "write 可写"],
    ["full", "full 完全"],
  ]);
  const swTasks = dswitch(cfg.allowRemoteTasks);
  const swTools = dswitch(cfg.allowRemoteTools);
  const swFiles = dswitch(cfg.allowRemoteFiles);
  const swPriv = dswitch(cfg.privateNetwork);
  const swRelay = dswitch(cfg.relay);
  const numTasks = document.createElement("input");
  numTasks.type = "number";
  numTasks.value = cfg.maxConcurrentTasks || 0;
  const numFile = document.createElement("input");
  numFile.type = "number";
  numFile.value = cfg.fileMaxBytes || 0;
  const numPort = document.createElement("input");
  numPort.type = "number";
  numPort.value = cfg.listenPort || 0;
  sec2.append(
    drow("接受远端任务派发", "allowRemoteTasks", swTasks.el),
    drow("远端任务级别", "remoteTaskLevel", levelSel),
    drow("允许 peer 直调本节点工具", "allowRemoteTools（mesh_forward 等）", swTools.el),
    drow("允许 trusted peer 收发文件", "allowRemoteFiles（进上传暂存区）", swFiles.el),
    drow("最大并发任务", "maxConcurrentTasks", numTasks),
    drow("单文件上限（字节）", "fileMaxBytes（0 = 256MiB 默认）", numFile),
    drow("固定监听端口", "listenPort（0 = 随机；种子节点建议固定）", numPort),
    drow("私有网络强制 PSK", "privateNetwork", swPriv.el),
    drow("充当中继节点", "relay（公网/固定 IP 的种子节点）", swRelay.el),
  );
  const tp = document.createElement("textarea");
  tp.className = "dtextarea";
  tp.placeholder = "trustedPeers：受信 peerID 一行一个（空 = 同 token 全部节点受信）";
  tp.value = (cfg.trustedPeers || []).join("\n");
  sec2.appendChild(drow("受信节点白名单", "trustedPeers", tp));
  // Token 输入：恒发空串（ConfigPut 空则保留磁盘现值）——回传快照会把手改的
  // mesh.json 覆盖回旧值；填新 token 即换网络，保存后节点重启生效
  const tokIn = document.createElement("input");
  tokIn.type = "password";
  tokIn.placeholder = "留空保留现值（粘贴新 token 即换网络）";
  tokIn.autocomplete = "off";
  sec2.appendChild(drow("网络 Token", "mesh.json 里的 token；所有节点同 token 才能互通", tokIn));
  body.appendChild(sec2);

  // 保存
  const save = document.createElement("button");
  save.className = "primary";
  save.textContent = "保存 Mesh 权限";
  save.addEventListener("click", async () => {
    const out = {
      token: tokIn.value.trim(),
      name: cfg.name || "",
      roles: cfg.roles || [],
      bootstrapPeers: cfg.bootstrapPeers || [],
      cwds: cfg.cwds || {},
      forwards: cfg.forwards || [],
      allowRemoteTasks: swTasks.inp.checked,
      remoteTaskLevel: levelSel.value,
      allowRemoteTools: swTools.inp.checked,
      allowRemoteFiles: swFiles.inp.checked,
      privateNetwork: swPriv.inp.checked,
      relay: swRelay.inp.checked,
      maxConcurrentTasks: Number(numTasks.value) || 0,
      fileMaxBytes: Number(numFile.value) || 0,
      listenPort: Number(numPort.value) || 0,
      trustedPeers: tp.value.split("\n").map((s) => s.trim()).filter(Boolean),
    };
    save.disabled = true;
    try {
      const j = await api("/api/mesh/config", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(out),
      }).then((r) => r.json());
      if (j.ok === false) throw new Error(j.error || "保存失败");
      setStatusText(j.restarted ? "已保存并重启 mesh 节点（权限即时生效）" : "已保存（节点未运行，启动时生效）");
      setTimeout(() => {}, 0);
    } catch (e) {
      setStatusText("保存失败：" + String(e.message || e), true);
    }
    save.disabled = false;
  });
  body.appendChild(save);

  // 运行时信息（沿用 webui 渲染；未运行时静默跳过）。渲染进独立容器：
  // renderMeshModal 会清空容器，直接传 body 会把上面的开关/权限表单一起抹掉，
  // 节点运行时就没法停节点、改配置了。
  try {
    const r = await api("/api/mesh");
    if (state.settingsTab !== tab) return;
    if (r.ok) {
      const m = await r.json();
      peerNames.clear();
      for (const p of m.peers || []) {
        if (p && p.id && p.profile && p.profile.name) peerNames.set(p.id, p.profile.name);
      }
      const runtime = document.createElement("div");
      const rtHead = document.createElement("div");
      rtHead.className = "mesh-section-title";
      rtHead.textContent = "运行时信息";
      runtime.appendChild(rtHead);
      body.appendChild(runtime);
      renderMeshModal(runtime, m);
    }
  } catch { /* 未运行：不追加运行时信息 */ }
}
