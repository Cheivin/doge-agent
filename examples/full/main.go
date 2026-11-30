// 电池：harness.AgentSession 装配 loop + 会话持久化 + 工具 + 权限 + 提示词。
// 用本地 httptest 模拟 OpenAI 兼容流，不访问外网。
package main

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"

	"github.com/Cheivin/doge-agent/components/catalog"
	"github.com/Cheivin/doge-agent/examples/internal/fake"
	"github.com/Cheivin/doge-agent/harness"
	"github.com/Cheivin/doge-agent/lib/loop/ai"
	"github.com/Cheivin/doge-agent/lib/models"
	"github.com/Cheivin/doge-agent/lib/session"
)

func main() {
	dir, err := os.MkdirTemp("", "full-*")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"full: hello from the harness\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	agentDir := filepath.Join(dir, "agent")
	auth := models.LoadAuthStore(filepath.Join(agentDir, "auth.json"))
	rt := models.NewModelRuntime(auth).UseBuiltin(catalog.RegisterAll)
	rt.Models.AddProvider(&ai.Provider{ID: "mock", Name: "Mock", BaseURL: srv.URL, RequiresKey: false})
	rt.Models.AddModel(&ai.Model{
		ID: "m", API: ai.APIOpenAICompletions, Provider: "mock", BaseURL: srv.URL,
		ContextWindow: 100000, MaxTokens: 4096,
	})
	model, _, err := rt.ResolveModel("mock/m")
	if err != nil {
		panic(err)
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	sess, err := harness.NewAgentSession(harness.AgentSessionOptions{
		Cwd:            dir,
		Logger:         logger,
		Paths:          harness.Paths{AgentDir: agentDir, ProjectDir: ".agent"},
		Identity:       harness.Identity{Name: "example", EnvPrefix: "EXAMPLE"},
		Model:          model,
		SessionManager: session.NewSessionManager(filepath.Join(agentDir, "sessions")),
		ModelRuntime:   rt,
	})
	if err != nil {
		panic(err)
	}
	if err := sess.Prompt("hello"); err != nil {
		panic(err)
	}
	sess.WaitForIdle()
	fmt.Println("session:", sess.CurrentSessionID())
	fmt.Println("reply:", fake.LastAssistantText(sess.CurrentMessages()))
}
