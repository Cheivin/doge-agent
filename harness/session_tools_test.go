package harness

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/Cheivin/agentkit/loop/agent"
	"github.com/Cheivin/agentkit/loop/ai"
	"github.com/Cheivin/agentkit/models"
	"github.com/Cheivin/agentkit/session"
)

// stubTool 返回只占位的会话级工具
func stubTool(name string) *agent.AgentTool {
	return &agent.AgentTool{
		Name:        name,
		Description: name,
		Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
		Execute: func(string, map[string]any, context.Context, agent.AgentToolUpdateCallback) (*agent.AgentToolResult, error) {
			return &agent.AgentToolResult{}, nil
		},
	}
}

// assertHasTool 断言会话的 live agent 上挂着指定工具
func assertHasTool(t *testing.T, s *AgentSession, name string) {
	t.Helper()
	for _, tool := range s.Agent.State().Tools {
		if tool.Name == name {
			return
		}
	}
	t.Fatalf("tool %q missing on session", name)
}

// TestSessionToolBuildersCoexist 多个会话级工具工厂必须共存：后注册的不能顶掉
// 先注册的，且 fork 要把每个工厂都重建一份（否则 web fork 会静默丢工具）
func TestSessionToolBuildersCoexist(t *testing.T) {
	dir := t.TempDir()
	manager := session.NewSessionManager(filepath.Join(dir, "sessions"))
	auth := models.LoadAuthStore(filepath.Join(dir, "auth.json"))
	runtime := models.NewModelRuntime(auth)
	model := &ai.Model{ID: "tiny", API: ai.APIOpenAICompletions, Provider: "mock", ContextWindow: 1000}

	sess, err := NewAgentSession(AgentSessionOptions{
		Cwd:            dir,
		Model:          model,
		SessionManager: manager,
		ModelRuntime:   runtime,
	})
	if err != nil {
		t.Fatalf("new session: %v", err)
	}

	sess.AddSessionToolsBuilder(func(*AgentSession) []*agent.AgentTool {
		return []*agent.AgentTool{stubTool("first")}
	})
	sess.SetExtraToolsBuilder(func(*AgentSession) []*agent.AgentTool {
		return []*agent.AgentTool{stubTool("second")}
	})
	assertHasTool(t, sess, "first")
	assertHasTool(t, sess, "second")

	forkSession, err := manager.CreateSession(dir)
	if err != nil {
		t.Fatalf("create fork session: %v", err)
	}
	fork, err := sess.forkTo(forkSession)
	if err != nil {
		t.Fatalf("fork: %v", err)
	}
	assertHasTool(t, fork, "first")
	assertHasTool(t, fork, "second")
}
