# doge 目标重注入设计（system-reminder）

长对话里模型会逐渐偏离用户最初交代的事，压缩之后更彻底——摘要只留结论，原始
诉求被冲掉。本设计在**每次采样请求前**把原始诉求重新送进上下文，模型看得见、
会话文件不落痕迹。

## 1. 注入点与红线

注入发生在 `agentkit/loop/agent` 的 `streamAssistantResponse`：构造本次请求的
`llmCtx` 时，把提醒**追加到 `stripOrphanedToolCalls(current.Messages)` 的结果末尾**。

四条红线，缺一不可：

1. **只进本次请求**——提醒只存在于 `llmCtx.Messages`，不写回 `current.Messages`。
2. **不 emit**——不产生任何 `AgentEvent`，因此 TUI / Web 不会渲染出这条消息。
3. **不落盘**——`EventAgentEnd.Messages` 与 `TurnContext.NewMessages` 都不含它，
   会话 JSONL 里不会有提醒噪音，导出与统计也不受影响。
4. **不计入压缩预算**——`checkCompaction` / `FindCutPoint` 走会话条目，提醒不在其中，
   不会因为复述目标而触发新一轮压缩。

**追加在末尾**是缓存前提：doge 的模型适配器不设显式 cache breakpoint，prompt 缓存
完全依赖提供商的前缀匹配。插进历史中间会改变前缀导致缓存失效；追加末尾则每次请求
的历史前缀与上一次完全一致，只多一条小消息的增量 token。

## 2. 内核钩子（agentkit）

```go
// AgentOptions
BeforeRequest func(ctx *AgentContext, turn int) []*ai.Message
```

- `turn` 是本次运行内的**请求序号**，从 0 起，跨内外两层循环（工具轮 + follow-up）
  累计，由 loop 持有计数，宿主保持无状态。
- 每次采样请求前调用一次；返回 `nil` 表示本次不注入。
- 内核不关心提醒内容、来源与频率——这些全归宿主。同一个注入点可供预算可见性、
  工具组变更、上下文压力等提醒复用。

宿主侧已有钩子：`BeforeToolCall` / `AfterToolCall`（工具调用前后）、
`PrepareNextTurn`（一轮结束后）、`BeforeRequest`（采样请求前）。

## 3. doge 侧策略（harness）

### 3.1 目标来源

`AgentSession.Prompt` 在 `expandCommands` **之前**截取用户原文记为本次运行的目标：

- 记原文而非展开结果——`/skill:name` 展开后是整篇 SKILL.md，复述它没有意义。
- 运行中（`IsStreaming`）走 `Steer` 的消息**不重置**目标：它是对当前任务的追加
  指令，不是新任务。
- fork 出的新会话不继承目标，首次 `Prompt` 时才建立。

### 3.2 长度上限

`truncateGoal` 把目标截到 `goalMaxBytes`（2000 字节），按 rune 边界回退，避免把
多字节字符切成半个。首条消息可能是整篇文档，超出部分不复述。

### 3.3 频率

`reminderEveryNTurns = 6`，命中条件 `(turn+1) % 6 == 0`：

- `turn` 为 0 时目标就是最新消息，复述纯浪费，故首轮不注入。
- 频率够密能纠偏，够疏不占预算。

### 3.4 压缩后强制复述

`Compact()` 重建 transcript 后置 `remindGoal = true`，`beforeRequest` 在**下一个
请求**强制注入一次，读后即清。

不复述进重建后的消息列表：那样内存里的 transcript 会比会话文件多一条消息（既不
emit 也不落盘，重载即丢），而且多出来的消息会被下一次 `FindCutPoint` 算进 token
预算，成为"注入 → 又超限 → 再压缩"的引信。走钩子则提醒始终不占预算、不入库。

### 3.5 措辞

`<system-reminder>` 包裹的 user 消息：

```text
<system-reminder>
The user's original request for this task:

<目标原文>

Stay on this request. If it is already satisfied, say so instead of starting unrelated work.
</system-reminder>
```

## 4. 测试

- `agentkit/loop/agent`：`TestBeforeRequestHook` 断言提醒落在请求末尾、每次请求只有
  当次注入的那一条、`turn` 逐次递增，且 `State()` / `TurnContext.NewMessages` /
  `EventAgentEnd.Messages` 三条落盘通道都不含提醒。
- `doge/harness`：`TestBeforeRequestGoalReminder` 覆盖间隔、首轮不注入、压缩后强制
  一次且只生效一次、无目标不注入；`TestTruncateGoal` 覆盖 rune 边界截断。
