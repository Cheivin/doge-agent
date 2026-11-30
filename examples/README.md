# 组合示例（外部消费者）

这些示例只 import 库的公开包，不依赖 `app/` 下的任何东西，用来验证原子组件的可组合性：

| 目录 | 组合 | 说明 |
|---|---|---|
| `loop-only` | **最小单元**：`agent` + `ai` | 自己的网关（StreamFn）+ 注入的 slog logger + 一个自定义工具；不依赖任何存储/权限/技能 |
| `loop-mcp` | + `mcp` | MCP manager 产出的工具挂到 Agent（无 server 时为空） |
| `loop-skills` | + `skills` + `prompts` | 加载 SKILL.md、挂 skill 工具、组装带技能块的提示词 |
| `full` | + `harness` + `models` + `session` | 电池层：会话持久化 + 工具 + 权限 + 提示词（本地 mock LLM） |

运行（无需网络、不写用户目录）：

```bash
cd examples && go run ./loop-only && go run ./loop-mcp && go run ./loop-skills && go run ./full
```

`examples/` 是独立 Go module，通过 `replace ../<组件>` 消费本地二方库；将来组件迁到各自
仓库后，把 replace 换成真实版本即可。
