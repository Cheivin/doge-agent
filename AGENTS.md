# AGENTS.md

doge：交互式编码 agent CLI（Go 1.26+，macOS/Linux，单二进制零依赖）。TUI / Web 控制台 /
桌面客户端三种界面共享同一 agent 内核，可选 P2P mesh（`-tags mesh` 编译开关）。

## 常用命令

```bash
make build            # 默认构建 → dist/doge（不含 mesh，不引入 libp2p）
make build-mesh       # mesh 构建 → dist/doge-mesh
make test             # 根库 + mcp + app 的测试
make vet              # 根库 + mcp + app 的 go vet（先跑 guard）
make guard            # 抽离不变量：lib/ 自封闭、loop 依赖白名单、doge/mcp 侧不 import app
make test-race        # 合并前完整回归（根库 + mcp + app，-race）
make tidy             # 根库 + mcp + app + desktop + examples 的 go mod tidy
make examples         # 运行组合示例（外部消费者冒烟，离线）

# mesh 回归（默认 + mesh 双配置都要过；mesh 只在 app 模块内）
cd app && go vet -tags mesh ./...
cd app && go test -tags mesh -race ./internal/mesh/...

# 桌面客户端（app/desktop/ 是独立 Go module，macOS 需 CGO）
make desktop
cd app/desktop && go vet ./... && go test ./...
```

## 目录地图

仓库分层：根 module 是**库**（`github.com/Cheivin/doge-agent/…`，供其他项目 import），
`app/` 是 **doge 应用层**（嵌套 module：CLI、TUI、Web、桌面、mesh），`mcp/` 是
**MCP 可选扩展**（嵌套 module，自带 go-sdk 依赖，不进默认构建的根库）。根库内部按
「`lib/` 抽离集 → `components/` doge 侧可选件 → `harness/` 电池」组织，只允许向下依赖，
且不得 import `app/`。`lib/` 是未来独立底层库的完整内容，由 `make guard` 强制自封闭。

库（根 module）：

```text
lib/                抽离集（未来独立底层库的全部内容；不得 import 本仓库其他包）
  loop/             最小单元：一个 agent 循环
    agent/          循环内核：流式 turn、双队列、工具编排、并发控制、hook
    ai/             内置模型请求层：OpenAI Responses / Chat Completions / Anthropic Messages
  tools/            内置工具（read / write / edit / bash / grep / code PTC）
  permissions/      权限层（策略、风险分级、通配匹配）
  skills/           SKILL.md 加载、提示词块、skill 工具
  prompts/          系统提示词组装、全局/项目上下文、模板
  session/          append-only JSONL 会话存储、分支、管理器
  compaction/       压缩阈值/切点/摘要提示词（纯函数）
  models/           凭据存储、自定义模型、模型运行时（内置目录经 UseBuiltin 注入）
  logging/          日志默认值（nil → 丢弃），库与电池共用
  internal/pattern/ 零依赖 glob 匹配（permissions 专用；mcp 有内联副本）
components/         doge 侧可选件（不随库抽离）
  catalog/          内置厂商与模型目录（纯数据，doge 的取舍）
  uploads/          上传暂存区（Web/mesh）
harness/            会话层（电池）：装配会话、压缩、技能、提示词、模型与内置工具
  automation/       定时任务（可选的 harness 扩展）
```

MCP 扩展（`mcp/`，嵌套 module，replace 指回仓库根）：

- MCP 接入：manager、代理工具、directTools 提升、磁盘缓存；仅 app/desktop/examples
  消费，`lib/` 与根 go.mod 不含 go-sdk

应用（`app/`，嵌套 module）：

- `app/cmd/doge/` — CLI 入口与 CLI 专属功能（print 模式、HTML 导出、ZCode 会话迁移）
- `app/internal/app/` — 装配层；mesh 边界用 `mesh_stub.go` / `mesh_mesh.go` 按 build tag 拆分
- `app/internal/ui/` — bubbletea TUI
- `app/internal/web/` — Web 控制台（API + WebSocket）；`app/internal/webui/static/` 是原生
  HTML/JS/CSS，go:embed 内嵌，无构建步骤
- `app/internal/console/` — 控制台的传输无关操作层（Web 与桌面共用）
- `app/internal/logx/` — 进程文件日志 + `logx.Default()`（slog ∪ 文件，注入给组件）
- `app/internal/guide/` — 使用指南 `guide.md` 随二进制分发（go:embed），以 `guide` 工具暴露
- `app/internal/mesh/` — P2P 层：接口、协议、token 与配置无 tag（默认构建也编译），`libp2p/` 实现在 `-tags mesh` 下编译
- `app/desktop/` — wails v3 桌面客户端，独立 Go module（replace 指回仓库根）

其他：`examples/` — 组合示例（独立 module，只 import 公开包）；`docs/` — 设计文档；
`docs/internal/` 内部设计稿；`research/`（本地参考资料，不入库）

## 硬性约定

- **组件依赖**：根 module 内只允许向下依赖（见设计文档的 DAG）；`lib/` 子树自封闭
  （`make guard` 强制，抽离不变量）；`app/` 是嵌套 module，通过 `replace` 消费根库；
  mcp、desktop、examples 同样嵌套。新增依赖后跑 `make tidy`。
- **注入而非全局**：组件日志走 stdlib `slog`（默认丢弃，宿主注入 `*slog.Logger`）；
  模型请求默认走内置 `lib/loop/ai`（`AgentOptions.Models` 配置凭据/HTTP 等），
  `agent.StreamFn` 可整体接管；doge 自己的文件日志在 `app/internal/logx`，不进入库。
- **两层结构**：库里的包（`lib/*` / `components/*` / `harness` / `harness/automation`）
  不得 import `app/` 下的路径；`app/internal/` 由编译器拦截，其余靠 review（`make guard` 兜底）。
- **默认构建不引入 libp2p**：mesh 相关代码全部藏在 `-tags mesh` 之后，跨包边界走
  stub/real 文件对（参考 `app/internal/app/mesh_stub.go`）。新增 mesh 能力时默认构建必须照常编译通过。
- **改用法/配置必须同步 `app/internal/guide/guide.md`**：它 go:embed 进二进制，是 agent 回答
  用法问题的唯一来源；`docs/usage.md` 只是指向说明。
- **会话惰性创建**：启动不得产生任何磁盘痕迹（连会话目录都不建），首条消息落盘时才创建目录与文件。
- **配置与数据都在 `~/.doge/agent/`**（`DOGE_CODING_AGENT_DIR` 可覆盖）。测试不要依赖真实
  用户目录，用该环境变量指到临时目录。
- **版本发布**：更新 Makefile 的 `VERSION`，release commit 用 `doge x.y.z` 格式；日常 commit
  用 `type: 中文描述`（feat/fix/docs/perf/refactor/build/chore）。
- `.zcodeignore` 上半部分同步自 `.gitignore`，改了 `.gitignore` 记得同步。

## 代码风格

- 注释中文、一行式（`// 标识符 中文短语`），步骤注释四到八字动宾短语；不写 @param 式文档。
- 错误消息英文小写；日常错误直接 `return err` 不层层包装；启动失败 panic，运行期可降级
  错误记日志继续、影响正确性的向上返回。
- 日志走 slog 键值对，消息格式 `模块 中文短语`，动作三态（开始/完成/失败），错误键统一 `err`。
- 测试只用标准库 testing，断言 `t.Fatalf`；合并前跑 `-race`。
- struct 用 `type (...)` 分组，字段行尾中文注释，receiver 单字母。

## 文档

- 各子系统设计：`docs/*-design.md`（mcp / mesh / skills / file-transfer / automation / onboarding）与 `docs/web-api.md`
- 内部设计稿（agent 设计、loop 护栏等）：`docs/internal/`
- 动大模块先补设计文档再动代码（mermaid 图 + 取舍表）。
