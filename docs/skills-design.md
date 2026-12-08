# doge Skills 闭环设计：渐进式披露 + 三条调用路径

## 1. 目标

把 doge 的 skills 功能从"半截"补齐成闭环：

- 模型能**发现**已安装的技能（系统提示里只给 name + description，渐进式披露）。
- 模型能**主动加载**技能正文并照着执行（`skill` 工具）。
- 用户能**显式触发**技能且内容必然送达（`/skill:name` 直注正文）。
- 模型/用户发出的 `<skill name location/>` 调用块被 harness 识别并回填内容。

## 2. 闭环设计

三条调用路径全部闭合，模型主动或用户显式都能把技能正文送进上下文：

```
发现：SkillsDirs → LoadSkills → <available_skills>(name+description+location)
                      │
      ┌───────────────┼───────────────────────┐
      │               │                       │
 ① skill 工具     ② /skill:name 斜杠     ③ <skill name location/> 块
 (模型主动)       (用户显式)              (模型/用户发出的调用块)
 返回正文         正文直注用户消息         prepareNextTurn 扫描 → FollowUp 注入
```

- **① `skill` 工具**（新增 `harness/skill_tool.go`）：`skill(name=...)` 返回该技能
  完整正文 + location + 资源提示；unknown 列出可用技能；`disable-model-invocation` 拒绝并
  提示用户用 `/skill:`。有技能时注册进会话工具集。
- **② `/skill:` 直注**（`ExpandSkillCommand` 改造）：展开为用户消息，顶部保留
  `<skill name location/>` 标记，随后直接内嵌完整正文 + 参数，不依赖模型二次配合。
- **③ 块解析回填**（新增 `ResolveSkillBlocks` + `AgentSession.prepareNextTurn`）：
  每轮 turn 结束后扫描 assistant 文本里的 `<skill name="..." location="..."/>` 块，
  按 name 在已加载技能里解析（绝不按模型给的任意路径读文件），正文作为 FollowUp
  用户消息注入下一轮。去重、跳过 unknown/disabled。
- **提示词说明**（`FormatSkillsForPrompt` 改造）：`<available_skills>` 末尾加一行
  "用 skill 工具按 name 加载完整说明"；disabled 技能不进列表。

安全约束：`ResolveSkillBlocks` 只按 name 从会话已加载技能解析，location 仅作展示，
不成为任意文件读取通道。

## 3. API 与 WebUI 适配

- **API（只读）**：`GET /api/skills`（已装技能摘要）、`GET /api/skills/{name}`
  （详情：正文 + 文件树）、`GET /api/session/skills`（会话已加载技能）、
  `/api/config` 的 `skills` 段（dirs/count/names）。列表与详情每次请求即时重扫
  磁盘，增删无需重启。接口文档见 `docs/web-api.md` §4.12。
- **WebUI**：状态栏新增 `✦ Skills` 按钮 → 模态面板：本会话技能（skill 工具背后
  的集合，标注"可模型调用/仅手动"）+ 已安装技能卡片（description、正文大小、
  「查看正文 / 文件」展开 SKILL.md 正文与 references/scripts/templates 文件树、
  发现目录）。纯 vanilla JS，复用 MCP 面板的 modal/section/badge 样式与委托事件模式。
