package harness

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cheivin/doge-agent/ai"
	"github.com/Cheivin/doge-agent/models"
	"github.com/Cheivin/doge-agent/prompts"
	"github.com/Cheivin/doge-agent/session"
)

func TestLoadGlobalContext(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DOGE_CODING_AGENT_DIR", dir)
	if got := prompts.LoadGlobalContext(GlobalContextFile()); got != "" {
		t.Fatalf("empty agent dir should yield no global context, got %q", got)
	}
	global := filepath.Join(dir, "AGENTS.md")
	if err := os.WriteFile(global, []byte("v1 全局指令"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := prompts.LoadGlobalContext(GlobalContextFile()); got != "v1 全局指令" {
		t.Fatalf("global context = %q", got)
	}

	// 会话级：新会话带上全局块，改文件 + ReloadConfig 后热生效
	proj := t.TempDir()
	srv := startCompletionsServer(t, func(req map[string]any) []string {
		return []string{
			`{"choices":[{"delta":{"content":"ok"}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
			`[DONE]`,
		}
	})
	defer srv.Close()
	auth := models.LoadAuthStore(filepath.Join(dir, "auth.json"))
	runtime := models.NewModelRuntime(auth)
	runtime.Models.AddProvider(&ai.Provider{ID: "mock", Name: "Mock", BaseURL: srv.URL, RequiresKey: false})
	runtime.Models.AddModel(&ai.Model{
		ID: "mock-model", API: ai.APIOpenAICompletions, Provider: "mock", BaseURL: srv.URL,
		ContextWindow: 100000, MaxTokens: 4096,
	})
	model, _, err := runtime.ResolveModel("mock/mock-model")
	if err != nil {
		t.Fatal(err)
	}
	settings, err := LoadSettings(filepath.Join(dir, "settings.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	sess, err := NewAgentSession(AgentSessionOptions{
		Cwd:            proj,
		Model:          model,
		SessionManager: session.NewSessionManager(filepath.Join(dir, "sessions")),
		Settings:       settings,
		ModelRuntime:   runtime,
	})
	if err != nil {
		t.Fatal(err)
	}
	if p := sess.Agent.State().SystemPrompt; !strings.Contains(p, "v1 全局指令") {
		t.Fatalf("session prompt missing global context: %q", p[:200])
	}
	if err := os.WriteFile(global, []byte("v2 全局指令"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := sess.ReloadConfig(); err != nil {
		t.Fatal(err)
	}
	if p := sess.Agent.State().SystemPrompt; !strings.Contains(p, "v2 全局指令") {
		t.Fatalf("reload did not pick up global context change: %q", p[:200])
	}
}
