# doge 首跑配置引导设计（first-run setup / 密钥管理）

关联：`automation-design.md`、`web-api.md` §4.7（config 端点既有规范）、
`doge-agent-design.md`（配置体系全景）。

## 1. 目标与场景

一句话：**新用户（新机器）打开桌面端或 Web 控制台，即被引导完成
"选服务商 → 粘贴 API key → 选默认模型"三步，写盘后立即可对话；
密钥与默认模型从此在设置中心可管，全程无需手工编辑任何文件。**

| # | 场景 | 现状体验 | 目标体验 |
|---|---|---|---|
| S1 | 全新安装，无任何 key | 界面正常启动，模型下拉靠兜底显示一项（openai/gpt-5.2），发第一条消息才报 `MissingAPIKeyError`，且文案只指路环境变量与 `--api-key` | 首跑向导自动出现，三步配完即用 |
| S2 | 有 key（环境变量或 auth.json）但没设默认模型 | 启动兜底 openai/gpt-5.2——用户 key 若是 deepseek 的，首次请求即失败 | 轻量提示"选个默认模型"（横幅/一步向导，可跳过） |
| S3 | 自定义 OpenAI 兼容网关（聚合站） | 要手工编辑 models.json + auth.json 两个文件 | 向导"自定义服务商"路径：baseUrl + key + 模型 id 一次配完 |
| S4 | 想跳过（打算用环境变量 / local 端点 / 稍后再配） | — | 明确的"跳过"出口；设置中心随时重入 |

**非目标**：不做账号体系/登录（桌面无登录门；Web 的 token 门保持现状）；不做
key 的云同步；不做多套 profile 切换。

## 2. 总体设计

### 2.1 就绪判定：从真实状态推导，不设哨兵文件

后端在 `GET /api/config` 总览响应中新增 `setup` 节（桌面 `Overview` 同步）：

```json
"setup": {
  "ready": true,            // 有可用模型（AvailableModels 非空）且已设默认模型
  "hasUsableModel": true,   // len(AvailableModels()) > 0（key 或本地端点任一）
  "hasDefaultModel": false  // settings.defaultProvider + defaultModel 均非空
}
```

前端据 `setup` 决定形态：`!hasUsableModel` → 首跑向导（S1）；
`hasUsableModel && !hasDefaultModel` → 一步式"选默认模型"横幅（S2，可关）；
`ready` → 无感。不写"已完成引导"标记文件——**就绪与否永远由配置真实状态推导**，
清掉配置或换机器自然重现引导，状态永不漂移。

### 2.2 首跑向导（桌面 / Web 同一流程，两份前端各自实现）

```
┌ 首跑向导（全屏遮罩，可跳过）─────────────────────────────┐
│ ① 选服务商                                               │
│    [DeepSeek] [通义千问] [智谱 GLM] [Z.ai] [Moonshot]     │
│    [OpenAI] [Anthropic] [OpenRouter]                     │
│    ── 或 ──                                              │
│    [自定义 OpenAI 兼容服务]（baseUrl + 模型 id，S3 路径） │
│ ② 粘贴 API key                                           │
│    密码框（掩码）·"存入 ~/.doge/agent/auth.json（0600，  │
│    仅本机）· 也可改用环境变量 OPENAI_API_KEY"（按所选     │
│    provider 显示对应变量名，需后端导出 EnvKeys）          │
│ ③ 选默认模型                                              │
│    该 provider 的内置模型单选（来自 ?all=1 目录）          │
│    自定义路径：模型 id + API 类型（默认 openai-completions）│
│ ④ 完成                                                   │
│    POST /api/config/auth          → key 落盘 + 热重载     │
│    [自定义路径先 POST /api/config/models → 模型落盘]      │
│    PUT  /api/config/settings      → 默认模型（下次启动）   │
│    POST /api/model                → 当前会话立即切换       │
│    关闭向导 → 模型下拉已列出可用模型                       │
└──────────────────────────────────────────────────────────┘
```

关键点：

- **向导是纯前端编排**——四个写入口全部是既有 API，后端零新增写路径；
- **双写默认模型**：settings 管下次启动、`POST /api/model` 管当前会话， bridging
  既有 `restartRequired` 语义，完成后无重启无等待；
- **不做 key 有效性验证请求**（P1）：写入后拉一次 `GET /api/models`，所选模型
  出现在可用列表即"本地配置生效"；key 是否真的对，等首次真实请求检验。真验证
  （发最小测试请求）为 P2 可选，各家端点不一（OpenAI 兼容有 `GET /v1/models`，
  Anthropic 无便宜端点），不值得 P1 复杂化；
- **跳过**：向导右上角"稍后再配"；`local` 端点用户与环境变量用户有明确出口。

### 2.3 密钥管理与默认模型进设置中心（长期能力，不止首跑）

首跑向导只解决"第一次"，日常增删改 key 是持续需求（现状改个 key 要手工编辑
auth.json）：

- 设置中心新 tab「密钥」（或并入模型 tab 顶部的"服务商与密钥"区，倾向前者——
  与模型管理职责分明）：
  - provider 行：名称 + baseUrl + key 掩码（`GET /api/config/auth`）+ 更新/删除
    （`POST` / `DELETE`，热重载即生效）；
  - "＋ 添加密钥"：选内置 provider 或输入自定义 provider 名 → 粘 key；
  - 行内徽标：该 provider 当前可用模型数（`?all=1` 目录交叉）。
- 模型管理 tab 顶部加"默认模型"下拉（可用模型中选）→ `PUT /api/config/settings`，
  提示"当前会话不受影响，已同步切换/下次启动生效"（同 3.2 双写策略）。
- 桌面端为上述全部先补 shim 接线（`/api/config`、`/api/config/auth` GET/POST/DELETE、
  `/api/config/settings` GET/PUT 各一行映射，模式同 `/api/config/models`）。

### 2.4 错误文案指路（三端共用一处修复）

`MissingAPIKeyError`（`agentkit/loop/ai/auth.go:70-79`）改为（以 openai 为例）：

> no API key for provider "openai". 在设置 → 密钥中添加，或设置环境变量
> OPENAI_API_KEY，或将密钥写入 ~/.doge/agent/auth.json（见 /help）。

桌面/Web 的转录错误渲染天然带出此文案；TUI 同。另将无 key 时的模型下拉兜底项
标注"未配置密钥"徽标（避免"看着有模型"的误导）。

## 3. 安全

- key 输入用密码框；显示永远走 `maskKey`（末 4 位）；任何 API 不回明文；
- auth.json 0600（`persistLocked` 现状）；key 不写日志、不进 telemetry（本就无 telemetry）;
- Web 端向导走既有 `requireAuth`（配好 web token 前提下才出现向导——token 门是
  前置安全层，不受影响）；桌面无端口无 token，本机即边界。
