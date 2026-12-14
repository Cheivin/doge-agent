/* doge 控制台共享控件库：自绘下拉（替换原生 <select>）、按钮菜单（接管已有
   按钮的弹层）与模态对话框（替换 window.confirm/prompt）。web 与 desktop 复用
   同一份，无构建步骤。组件保持原生控件的调用手感：.value 读写、change 事件、
   .disabled 均可，业务代码无需感知底层是自绘实现。 */

// CARET / CHECK 图标：下拉箭头与选中对勾，随 currentColor 走主题色
const CARET =
  '<svg viewBox="0 0 10 6" width="10" height="6" aria-hidden="true"><path d="M1 1l4 4 4-4" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"/></svg>';
const CHECK =
  '<svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true"><path d="M3.2 8.6l3 3 6.4-7" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/></svg>';

// normOpt 归一化选项：兼容纯字符串、[value, label] 二元组与对象三种写法
function normOpt(o) {
  if (typeof o === "string" || typeof o === "number") {
    return { value: String(o), label: String(o), desc: "", group: "", badges: [], disabled: false };
  }
  if (Array.isArray(o)) {
    return { value: String(o[0]), label: String(o[1]), desc: "", group: "", badges: [], disabled: false };
  }
  const value = String(o.value == null ? "" : o.value);
  return {
    value,
    label: String(o.label == null ? value : o.label),
    desc: o.desc || "",
    group: o.group || "",
    badges: o.badges || [],
    disabled: !!o.disabled,
  };
}

// 当前打开的弹层实例：同一时刻只允许一个
let activeSelect = null;

// mountPopup 弹层内核：接管触发器 el 的展开/收起、定位、键盘导航与外部点击关闭。
// createSelect（自建触发器）与 attachMenu（接管已有按钮）共用同一份实现。
function mountPopup(el, opts = {}) {
  const st = { options: [], value: "", open: false, pop: null, listEl: null, searchEl: null, hi: -1, visible: [] };
  el.setAttribute("aria-haspopup", "listbox");
  el.setAttribute("aria-expanded", "false");

  // notify 通知外部重绘触发器（createSelect 用；attachMenu 的文案归业务侧）
  const notify = () => {
    if (opts.onRender) opts.onRender();
  };

  // setOptions 替换选项：当前值仍在列表则保留，否则回落空（对齐原生 select）
  function setOptions(list) {
    st.options = (list || []).map(normOpt);
    if (!st.options.some((o) => o.value === st.value)) st.value = "";
    notify();
    if (st.open) {
      renderList();
      const cur = st.visible.findIndex((o) => o.value === st.value);
      setHi(cur >= 0 ? cur : firstEnabled());
    }
  }

  // setValue 程序赋值：与原生 select 一致，不派发 change
  function setValue(v) {
    st.value = String(v == null ? "" : v);
    notify();
  }

  // setHi 移动高亮项并滚入可视区
  function setHi(i) {
    const items = st.listEl ? st.listEl.querySelectorAll(".ui-select-opt") : [];
    if (!items.length) {
      st.hi = -1;
      return;
    }
    st.hi = ((i % items.length) + items.length) % items.length;
    items.forEach((n, k) => n.classList.toggle("hi", k === st.hi));
    const cur = items[st.hi];
    if (cur && cur.scrollIntoView) cur.scrollIntoView({ block: "nearest" });
  }

  // firstEnabled 首个可选下标（跳过禁用项），全禁用返回 -1
  function firstEnabled() {
    return st.visible.findIndex((o) => !o.disabled);
  }

  // renderList 按当前搜索词重绘选项列表
  function renderList() {
    const q = st.searchEl ? st.searchEl.value.trim().toLowerCase() : "";
    st.visible = st.options.filter(
      (o) =>
        !q ||
        o.label.toLowerCase().includes(q) ||
        o.value.toLowerCase().includes(q) ||
        o.desc.toLowerCase().includes(q),
    );
    st.listEl.textContent = "";
    let group = "";
    st.visible.forEach((o, i) => {
      if (o.group && o.group !== group) {
        group = o.group;
        const g = document.createElement("div");
        g.className = "ui-select-group";
        g.textContent = group;
        st.listEl.appendChild(g);
      }
      const item = document.createElement("button");
      item.type = "button";
      item.className = "ui-select-opt";
      item.setAttribute("role", "option");
      item.setAttribute("aria-selected", o.value === st.value ? "true" : "false");
      if (o.value === st.value) item.classList.add("current");
      if (o.disabled) {
        item.classList.add("disabled");
        item.setAttribute("aria-disabled", "true");
      }
      const label = document.createElement("span");
      label.className = "ui-opt-label";
      label.textContent = o.label;
      item.appendChild(label);
      if (o.desc) {
        const d = document.createElement("span");
        d.className = "ui-opt-desc";
        d.textContent = o.desc;
        item.appendChild(d);
      }
      if (o.badges.length) {
        const b = document.createElement("span");
        b.className = "ui-opt-badges";
        for (const t of o.badges) {
          const s = document.createElement("span");
          s.className = "menu-badge";
          s.textContent = t;
          b.appendChild(s);
        }
        item.appendChild(b);
      }
      const check = document.createElement("span");
      check.className = "ui-opt-check";
      check.innerHTML = CHECK;
      item.appendChild(check);
      item.addEventListener("click", (e) => {
        e.stopPropagation();
        commit(i);
      });
      st.listEl.appendChild(item);
    });
    if (!st.visible.length) {
      const empty = document.createElement("div");
      empty.className = "ui-select-empty";
      empty.textContent = q ? "无匹配项" : opts.emptyText || "暂无可选项";
      st.listEl.appendChild(empty);
    }
  }

  // commit 选中下标项：更新值、收起弹层、派发 change
  function commit(i) {
    const o = st.visible[i];
    if (!o || o.disabled) return;
    st.value = o.value;
    notify();
    close();
    el.focus();
    if (opts.onChange) opts.onChange(st.value);
    el.dispatchEvent(new Event("change", { bubbles: true }));
  }

  // place 按触发器位置定位弹层：宽度跟随触发器，默认向下，空间不足翻到上方
  function place() {
    if (!st.pop) return;
    const r = el.getBoundingClientRect();
    const gap = 6;
    // 宽度跟随触发器：下限取触发器宽度，opts.minWidth 可再抬高
    st.pop.style.minWidth = Math.max(Math.round(r.width), opts.minWidth || 0) + "px";
    const ph = st.pop.offsetHeight;
    const pw = st.pop.offsetWidth;
    let top = r.bottom + gap;
    if (top + ph > window.innerHeight - 8 && r.top - gap - ph > 8) top = r.top - gap - ph;
    st.pop.style.top = Math.max(8, Math.min(top, window.innerHeight - ph - 8)) + "px";
    const left = opts.align === "right" ? r.right - pw : r.left;
    st.pop.style.left = Math.max(8, Math.min(left, window.innerWidth - pw - 8)) + "px";
  }

  // onDocDown 点击外部关闭
  function onDocDown(e) {
    if (st.pop && st.pop.contains(e.target)) return;
    if (el.contains(e.target)) return;
    close();
  }

  // onScroll 页面滚动时跟随重定位，弹层内部滚动忽略
  function onScroll(e) {
    if (st.pop && e.target instanceof Node && st.pop.contains(e.target)) return;
    place();
  }

  // onKey 弹层打开期间的键盘导航
  function onKey(e) {
    if (!st.open) return;
    switch (e.key) {
      case "Escape":
        // 弹层吃掉 Esc：只收自己，不让外层容器（新建会话窗口等）跟着关
        e.preventDefault();
        e.stopPropagation();
        close();
        el.focus();
        break;
      case "ArrowDown":
        e.preventDefault();
        setHi(st.hi + 1);
        break;
      case "ArrowUp":
        e.preventDefault();
        setHi(st.hi - 1);
        break;
      case "Home":
        e.preventDefault();
        setHi(0);
        break;
      case "End":
        e.preventDefault();
        setHi(st.visible.length - 1);
        break;
      case "Enter":
        e.preventDefault();
        commit(st.hi);
        break;
      case "Tab":
        close();
        break;
      default:
        break;
    }
  }

  // open 展开弹层：getOptions / getValue 每次重读，选项随 state 变化无需手动刷新
  function open() {
    if (st.open || el.disabled) return;
    if (activeSelect && activeSelect !== el) activeSelect.close();
    if (opts.onOpen) opts.onOpen();
    if (opts.getOptions) setOptions(opts.getOptions());
    if (opts.getValue) setValue(opts.getValue());
    activeSelect = el;
    st.open = true;
    el.setAttribute("aria-expanded", "true");
    el.classList.add("is-open");

    const pop = document.createElement("div");
    pop.className = "ui-select-pop" + (opts.popClass ? " " + opts.popClass : "");
    if (opts.align === "right") pop.classList.add("align-right");
    const searchable = opts.searchable === true || (opts.searchable !== false && st.options.length >= 10);
    if (searchable) {
      const box = document.createElement("div");
      box.className = "ui-select-search";
      const input = document.createElement("input");
      input.type = "text";
      input.placeholder = "搜索…";
      input.spellcheck = false;
      input.autocomplete = "off";
      input.addEventListener("input", () => {
        renderList();
        setHi(firstEnabled());
      });
      box.appendChild(input);
      pop.appendChild(box);
      st.searchEl = input;
    } else {
      st.searchEl = null;
    }
    const list = document.createElement("div");
    list.className = "ui-select-list";
    list.setAttribute("role", "listbox");
    pop.appendChild(list);
    st.listEl = list;
    // 底部自定义区：放非选项动作（模型菜单的顾问入口）
    if (opts.renderFooter) {
      const foot = document.createElement("div");
      foot.className = "ui-select-foot";
      pop.appendChild(foot);
      opts.renderFooter(foot, { close });
    }
    st.pop = pop;
    document.body.appendChild(pop);

    renderList();
    const cur = st.visible.findIndex((o) => o.value === st.value);
    setHi(cur >= 0 ? cur : firstEnabled());
    place();

    if (st.searchEl) {
      st.searchEl.focus();
    } else {
      pop.tabIndex = -1;
      pop.focus();
    }

    document.addEventListener("mousedown", onDocDown, true);
    document.addEventListener("keydown", onKey, true);
    document.addEventListener("scroll", onScroll, true);
    window.addEventListener("resize", place);
  }

  // close 收起弹层并卸载监听
  function close() {
    if (!st.open) return;
    st.open = false;
    if (activeSelect === el) activeSelect = null;
    el.setAttribute("aria-expanded", "false");
    el.classList.remove("is-open");
    document.removeEventListener("mousedown", onDocDown, true);
    document.removeEventListener("keydown", onKey, true);
    document.removeEventListener("scroll", onScroll, true);
    window.removeEventListener("resize", place);
    if (st.pop) st.pop.remove();
    st.pop = null;
    st.listEl = null;
    st.searchEl = null;
    st.hi = -1;
  }

  // 触发器点击：展开/收起；吃掉冒泡，免得业务侧的全局 click 收口把刚开的关掉
  el.addEventListener("click", (e) => {
    e.stopPropagation();
    if (st.open) close();
    else open();
  });

  return { st, setOptions, setValue, open, close };
}

// expose 给触发器挂上统一的调用接口（value 访问器 + setOptions/open/close 等）
function expose(el, m) {
  Object.defineProperty(el, "value", {
    get: () => m.st.value,
    set: (v) => m.setValue(v),
    configurable: true,
  });
  el.setOptions = m.setOptions;
  el.setValue = m.setValue;
  el.open = m.open;
  el.close = m.close;
  el.getOptions = () => m.st.options.slice();
  return el;
}

// createSelect 自绘下拉：返回 <button> 触发器，替换原生 <select>
export function createSelect(opts = {}) {
  const placeholder = opts.placeholder || "请选择…";
  const el = document.createElement("button");
  el.type = "button";
  el.className = "ui-select" + (opts.className ? " " + opts.className : "");
  if (opts.title) el.title = opts.title;

  const valEl = document.createElement("span");
  valEl.className = "ui-select-value";
  const caretEl = document.createElement("span");
  caretEl.className = "ui-select-caret";
  caretEl.innerHTML = CARET;
  el.append(valEl, caretEl);

  let m = null;
  // renderValue 刷新触发器文案与占位态
  const renderValue = () => {
    const cur = m.st.options.find((o) => o.value === m.st.value);
    valEl.textContent = cur ? cur.label : placeholder;
    el.classList.toggle("is-placeholder", !cur);
  };

  m = mountPopup(el, Object.assign({}, opts, { onRender: renderValue }));
  expose(el, m);
  if (opts.options) m.setOptions(opts.options);
  if (opts.value != null) m.setValue(opts.value);
  if (opts.disabled) el.disabled = true;
  return el;
}

// attachMenu 接管已有按钮作为菜单触发器：按钮的外观与文案仍归业务侧维护
// （updateXxxBtn 之类），这里只负责弹层、键盘导航与定位
export function attachMenu(el, opts = {}) {
  expose(el, mountPopup(el, opts));
  return el;
}

// closeSelects 收起本模块打开的所有弹层：供业务侧统一收口（切到其它浮层时）
export function closeSelects() {
  if (activeSelect) activeSelect.close();
}

// uiDialog 自绘模态：confirm / prompt 的统一实现，返回 { ok, value }
export function uiDialog(opts = {}) {
  return new Promise((resolve) => {
    const backdrop = document.createElement("div");
    backdrop.className = "ui-dialog-backdrop";

    const box = document.createElement("div");
    box.className = "ui-dialog";
    box.setAttribute("role", "dialog");
    box.setAttribute("aria-modal", "true");

    const head = document.createElement("div");
    head.className = "ui-dialog-head";
    head.textContent = opts.title || "确认";

    const body = document.createElement("div");
    body.className = "ui-dialog-body";
    const msg = document.createElement("p");
    msg.className = "ui-dialog-msg";
    msg.textContent = opts.message || "";
    body.appendChild(msg);

    let input = null;
    if (opts.input) {
      input = document.createElement("input");
      input.type = opts.inputType || "text";
      input.className = "ui-dialog-input";
      input.value = opts.defaultValue || "";
      input.spellcheck = false;
      input.autocomplete = "off";
      body.appendChild(input);
    }

    const actions = document.createElement("div");
    actions.className = "ui-dialog-actions";
    const cancel = document.createElement("button");
    cancel.type = "button";
    cancel.className = "ui-btn";
    cancel.textContent = opts.cancelText || "取消";
    const ok = document.createElement("button");
    ok.type = "button";
    ok.className = "ui-btn " + (opts.danger ? "danger" : "primary");
    ok.textContent = opts.confirmText || "确定";
    actions.append(cancel, ok);

    box.append(head, body, actions);
    backdrop.appendChild(box);
    document.body.appendChild(backdrop);

    // done 收尾：卸载监听、移除节点、回传结果
    const done = (confirmed) => {
      document.removeEventListener("keydown", onKey, true);
      backdrop.remove();
      resolve({ ok: confirmed, value: input ? input.value : "" });
    };

    // focusables 焦点陷阱的候选序列
    const focusables = () => [input, cancel, ok].filter(Boolean);

    // onKey Esc 取消、Enter 确认、Tab 循环焦点
    function onKey(e) {
      if (e.key === "Escape") {
        // 模态吃掉 Esc：只关自己，不让外层容器跟着关
        e.preventDefault();
        e.stopPropagation();
        done(false);
      } else if (e.key === "Enter" && document.activeElement !== cancel) {
        e.preventDefault();
        done(true);
      } else if (e.key === "Tab") {
        const list = focusables();
        const i = list.indexOf(document.activeElement);
        e.preventDefault();
        const next = e.shiftKey
          ? (i <= 0 ? list.length - 1 : i - 1)
          : i < 0 || i === list.length - 1
            ? 0
            : i + 1;
        list[next].focus();
      }
    }

    cancel.addEventListener("click", () => done(false));
    ok.addEventListener("click", () => done(true));
    backdrop.addEventListener("mousedown", (e) => {
      if (e.target === backdrop) done(false);
    });
    document.addEventListener("keydown", onKey, true);

    if (input) {
      input.focus();
      input.select();
    } else {
      ok.focus();
    }
  });
}

// uiConfirm 确认框：resolve 布尔值
export const uiConfirm = (msg, o = {}) =>
  uiDialog(Object.assign({ title: "确认", message: msg }, o)).then((r) => r.ok);

// uiPrompt 输入框：resolve 字符串，取消返回 null（对齐 window.prompt）
export const uiPrompt = (msg, def, o = {}) =>
  uiDialog(Object.assign({ title: "输入", message: msg, input: true, defaultValue: def }, o)).then((r) =>
    r.ok ? r.value : null,
  );
