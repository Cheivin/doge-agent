package harness

import "github.com/Cheivin/doge-agent/components/session"

// RegisterActiveSession 把运行中的会话登记到管理器（键为会话文件路径）。
// 窗口切换/配置热重载据此解析到活跃实例，而不是脱离的分支副本。
func RegisterActiveSession(s *AgentSession) {
	if s == nil || s.SessionManager == nil {
		return
	}
	if cur := s.CurrentSession(); cur != nil {
		s.SessionManager.RegisterActive(cur.FilePath, s)
	}
}

// UnregisterActiveSession 移除登记（运行结束时调用）
func UnregisterActiveSession(s *AgentSession) {
	if s == nil || s.SessionManager == nil {
		return
	}
	if cur := s.CurrentSession(); cur != nil {
		s.SessionManager.UnregisterActive(cur.FilePath)
	}
}

// ActiveSession 解析会话文件路径对应的活跃实例（无则 nil）
func ActiveSession(mgr *session.SessionManager, filePath string) *AgentSession {
	if mgr == nil {
		return nil
	}
	s, _ := mgr.ActiveFor(filePath).(*AgentSession)
	return s
}

// ActiveSessions 列出全部活跃实例
func ActiveSessions(mgr *session.SessionManager) []*AgentSession {
	if mgr == nil {
		return nil
	}
	handles := mgr.ActiveHandles()
	out := make([]*AgentSession, 0, len(handles))
	for _, h := range handles {
		if s, ok := h.(*AgentSession); ok {
			out = append(out, s)
		}
	}
	return out
}
