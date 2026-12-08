package harness

import (
	"path/filepath"
	"testing"

	"github.com/Cheivin/agentkit/loop/ai"
	"github.com/Cheivin/agentkit/models"
	"github.com/Cheivin/agentkit/session"
)

// TestSummarizeJoinsDeltasOnce 摘要按 delta 累加：多个 delta 拼出的文本不能把
// 已生成的全文重复拼接
func TestSummarizeJoinsDeltasOnce(t *testing.T) {
	dir := t.TempDir()
	manager := session.NewSessionManager(filepath.Join(dir, "sessions"))
	auth := models.LoadAuthStore(filepath.Join(dir, "auth.json"))
	runtime := models.NewModelRuntime(auth)

	srv := startCompletionsServer(t, func(map[string]any) []string {
		return []string{
			`{"choices":[{"delta":{"content":"第一段"}}]}`,
			`{"choices":[{"delta":{"content":"第二段"}}]}`,
			`{"choices":[{"delta":{"content":"第三段"}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
			`[DONE]`,
		}
	})
	defer srv.Close()

	runtime.Models.AddProvider(&ai.Provider{ID: "mock", Name: "Mock", BaseURL: srv.URL, RequiresKey: false})
	runtime.Models.AddModel(&ai.Model{
		ID: "tiny", API: ai.APIOpenAICompletions, Provider: "mock", BaseURL: srv.URL,
		ContextWindow: 1000, MaxTokens: 64,
	})
	model, _, err := runtime.ResolveModel("mock/tiny")
	if err != nil {
		t.Fatalf("resolve model: %v", err)
	}

	sess, err := NewAgentSession(AgentSessionOptions{
		Cwd:            dir,
		Model:          model,
		SessionManager: manager,
		ModelRuntime:   runtime,
	})
	if err != nil {
		t.Fatalf("new session: %v", err)
	}

	entries := []*session.SessionEntry{
		{Type: session.EntryMessage, Message: ai.NewUserTextMessage("帮我看看这个项目")},
	}
	got, err := sess.summarize(entries)
	if err != nil {
		t.Fatalf("summarize: %v", err)
	}
	if want := "第一段第二段第三段"; got != want {
		t.Fatalf("summary = %q, want %q", got, want)
	}
}
