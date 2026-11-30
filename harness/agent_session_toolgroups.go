package harness

import (
	"errors"

	"github.com/Cheivin/doge-agent/agent"
	"github.com/Cheivin/doge-agent/logx"
)

// 会话级工具组：一组工具（如 MCP 代理 + direct 提升）作为整体挂载/卸载。
// 启用/停用只记录意图（pending），由 ReloadConfig 统一落地，让用户手动选择
// 生效时机——不打断正在进行的 run。

// toolGroup 一个可整体挂载/卸载的工具组。
type toolGroup struct {
	tools   []*agent.AgentTool
	mounted bool
	desired *bool // 待生效启停意图；nil = 无
}

// SetToolGroup 注入工具组并立即挂载（启动路径；幂等）。空工具忽略——
// 没有该组配置的进程不产生任何状态。
func (s *AgentSession) SetToolGroup(name string, tools []*agent.AgentTool) {
	if len(tools) == 0 {
		return
	}
	s.mu.Lock()
	if s.toolGroups == nil {
		s.toolGroups = map[string]*toolGroup{}
	}
	s.toolGroups[name] = &toolGroup{tools: tools, mounted: true}
	s.extraTools = append(s.extraTools, tools...)
	s.mu.Unlock()
	s.addSessionTools(tools)
}

// RefreshToolGroup 把工具组替换为给定集合——运行期新增/修改后由 reload
// 分发给活动会话。迁移语义：
//
//   - 会话从未有过该组 → 首次注入并挂载（默认启用）
//   - 已有组 → 原地换新，保持当前挂载状态（用户停用过的会话不会被悄悄打开）
//   - 有待生效的启停意图 → 尊重意图（applyToolGroups 在下次 reload 落地）
//
// tools 为空表示该组已无可用工具，整体卸载。
func (s *AgentSession) RefreshToolGroup(name string, tools []*agent.AgentTool) {
	s.mu.Lock()
	if s.toolGroups == nil {
		s.toolGroups = map[string]*toolGroup{}
	}
	g := s.toolGroups[name]
	if g == nil {
		g = &toolGroup{}
		s.toolGroups[name] = g
	}
	fresh := len(g.tools) == 0 && !g.mounted && g.desired == nil
	var on bool
	switch {
	case len(tools) == 0:
		on = false
	case fresh:
		on = true
	case g.desired != nil:
		on = *g.desired
	default:
		on = g.mounted
	}
	old := g.tools
	g.tools = tools
	unchanged := sameTools(old, tools) && on == g.mounted
	g.mounted = on
	if unchanged {
		s.mu.Unlock()
		return
	}
	oldSet := toolSetOf(old)
	newSet := toolSetOf(tools)
	extra := make([]*agent.AgentTool, 0, len(s.extraTools)+len(tools))
	for _, t := range s.extraTools {
		if oldSet[t] || (newSet[t] && !on) {
			continue
		}
		extra = append(extra, t)
	}
	if on {
		extra = append(extra, tools...)
	}
	s.extraTools = extra
	customPrompt := s.customPrompt
	sessionID := s.Session.Header.ID
	s.mu.Unlock()

	live := make([]*agent.AgentTool, 0, len(extra))
	for _, t := range s.Agent.State().Tools {
		if oldSet[t] || (newSet[t] && !on) {
			continue
		}
		live = append(live, t)
	}
	if on {
		live = append(live, tools...)
	}
	s.Agent.SetTools(live)
	s.Agent.SetSystemPrompt(s.buildSystemPrompt(customPrompt))
	logx.Infof("[session] %s tool group %q refreshed (%d tool(s), mounted=%v)",
		sessionID, name, len(tools), on)
}

// sameTools 指针级比较两组工具是否完全一致
func sameTools(a, b []*agent.AgentTool) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// toolSetOf 把工具切片转成指针集合
func toolSetOf(tools []*agent.AgentTool) map[*agent.AgentTool]bool {
	set := make(map[*agent.AgentTool]bool, len(tools))
	for _, t := range tools {
		set[t] = true
	}
	return set
}

// ToolGroupState 返回工具组状态：期望开关、实际挂载、是否有待生效变更。
// 无待生效变更时 desired == mounted。
func (s *AgentSession) ToolGroupState(name string) (desired, mounted, pending bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.toolGroups[name]
	if g == nil {
		return false, false, false
	}
	desired = g.mounted
	if g.desired != nil {
		desired = *g.desired
	}
	pending = g.desired != nil && *g.desired != g.mounted
	return desired, g.mounted, pending
}

// SetToolGroupEnabled 记录工具组启停意图。不立即改动工具集——由
// ReloadConfig 统一应用。返回错误表示该组尚未注入。
func (s *AgentSession) SetToolGroupEnabled(name string, on bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.toolGroups[name]
	if g == nil {
		return errors.New("no tool group \"" + name + "\" attached")
	}
	g.desired = &on
	return nil
}

// applyToolGroups 使待生效的启停落地：从 extraTools 与 live agent 移除/补回
// 对应工具组并重建 system prompt。由 ReloadConfig 调用；无变更时是 no-op。
func (s *AgentSession) applyToolGroups() {
	s.mu.Lock()
	if s.toolGroups == nil {
		s.mu.Unlock()
		return
	}
	type change struct {
		name  string
		on    bool
		tools []*agent.AgentTool
	}
	var changes []change
	for name, g := range s.toolGroups {
		if g.desired == nil || len(g.tools) == 0 {
			continue
		}
		on := *g.desired
		g.desired = nil
		if on == g.mounted {
			continue
		}
		g.mounted = on
		changes = append(changes, change{name: name, on: on, tools: g.tools})
	}
	if len(changes) == 0 {
		s.mu.Unlock()
		return
	}
	// 待应用组的工具从 extraTools 中整体摘除，再按新状态补回启用组
	all := make([]map[*agent.AgentTool]bool, len(changes))
	for i, c := range changes {
		all[i] = toolSetOf(c.tools)
	}
	removed := func(t *agent.AgentTool) bool {
		for _, set := range all {
			if set[t] {
				return true
			}
		}
		return false
	}
	extra := make([]*agent.AgentTool, 0, len(s.extraTools))
	for _, t := range s.extraTools {
		if !removed(t) {
			extra = append(extra, t)
		}
	}
	for _, c := range changes {
		if c.on {
			extra = append(extra, c.tools...)
		}
	}
	s.extraTools = extra
	customPrompt := s.customPrompt
	sessionID := s.Session.Header.ID
	s.mu.Unlock()

	// live 工具集同样按指针集合过滤，保留其它注入；SetTools/SetSystemPrompt
	// 在锁外（与 addSessionTools 同一模式）
	live := make([]*agent.AgentTool, 0, len(extra))
	for _, t := range s.Agent.State().Tools {
		if !removed(t) {
			live = append(live, t)
		}
	}
	for _, c := range changes {
		if c.on {
			live = append(live, c.tools...)
		}
	}
	s.Agent.SetTools(live)
	s.Agent.SetSystemPrompt(s.buildSystemPrompt(customPrompt))
	for _, c := range changes {
		state := "unmounted"
		if c.on {
			state = "mounted"
		}
		logx.Infof("[session] %s tool group %q %s (reload applied)", sessionID, c.name, state)
	}
}

// ---- MCP 便捷包装（doge 的会话级 MCP 启停沿用这些名字）----

// SetMcpTools 注入 MCP 工具组并立即挂载（等价 SetToolGroup("mcp", tools)）。
func (s *AgentSession) SetMcpTools(tools []*agent.AgentTool) { s.SetToolGroup("mcp", tools) }

// HasMcp 本进程是否给该会话注入过 mcp 工具组（与挂载与否无关）
func (s *AgentSession) HasMcp() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.toolGroups["mcp"] != nil
}

// RefreshMcpTools 替换会话的 mcp 工具组（语义见 RefreshToolGroup）。
func (s *AgentSession) RefreshMcpTools(tools []*agent.AgentTool) { s.RefreshToolGroup("mcp", tools) }

// McpState 返回本会话 MCP 状态（语义见 ToolGroupState）。
func (s *AgentSession) McpState() (desired, mounted, pending bool) {
	return s.ToolGroupState("mcp")
}

// SetMcpEnabled 记录本会话 MCP 启停意图（语义见 SetToolGroupEnabled）。
func (s *AgentSession) SetMcpEnabled(on bool) error { return s.SetToolGroupEnabled("mcp", on) }
