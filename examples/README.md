# 组合示例（外部消费者）

这些示例只 import 库的公开包，不依赖 `app/` 下的任何东西，用来验证原子组件的可组合性：

| 目录 | 组合 | 说明 |
|---|---|---|
| `loop-only` | **最小单元**：`lib/loop/agent` + `lib/loop/ai` | 自己的网关（StreamFn）+ 注入的 slog logger + 一个自定义工具；不依赖任何存储/权限/技能。即未来独立底层库的最小消费者 |
| `loop-builtin` | `lib/loop/agent` + 内置 `lib/loop/ai` | 不注入 StreamFn：loop 默认走内置请求层，`AgentOptions.Models` 配置凭据/HTTP，真 HTTP 打到本地 mock 服务 |
| `loop-mcp` | + `mcp`（独立模块） | MCP manager 产出的工具挂到 Agent（无 server 时为空） |
| `loop-skills` | + `lib/skills` + `lib/prompts` | 加载 SKILL.md、挂 skill 工具、组装带技能块的提示词 |
| `full` | + `harness` + `lib/models` + `lib/session` | 电池层（doge 侧 `harness`）：会话持久化 + 工具 + 权限 + 提示词（本地 mock LLM） |

`loop-only` / `loop-builtin` 只依赖 `lib/`（未来独立库），`full` 额外用到 doge 侧 `harness`
电池；搬仓时 loop 系示例随库迁走，`full` 留在 doge。

运行（无需网络、不写用户目录）：

```bash
cd examples && go run ./loop-only && go run ./loop-builtin && go run ./loop-mcp && go run ./loop-skills && go run ./full
```

`examples/` 是独立 Go module，通过 `replace github.com/Cheivin/doge-agent => ../` 消费本地库；
将来库发布版本后，把 replace 换成真实版本即可。
