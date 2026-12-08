package harness

import (
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Cheivin/agentkit/compaction"
	"github.com/Cheivin/agentkit/loop/ai"
	"github.com/Cheivin/agentkit/models"
	"github.com/Cheivin/agentkit/session"
)

// TestCheckCompactionOverflowRace 溢出恢复标记的读改必须原子：Prompt 与
// EventAgentEnd 会并发进入 checkCompaction，裸读裸写会让溢出重试触发两次
// （-race 下验证）
func TestCheckCompactionOverflowRace(t *testing.T) {
	dir := t.TempDir()
	manager := session.NewSessionManager(filepath.Join(dir, "sessions"))
	auth := models.LoadAuthStore(filepath.Join(dir, "auth.json"))
	runtime := models.NewModelRuntime(auth)

	srv := startCompletionsServer(t, func(map[string]any) []string {
		return []string{
			`{"choices":[{"delta":{"content":"summary"}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
			`[DONE]`,
		}
	})
	defer srv.Close()

	runtime.Models.AddProvider(&ai.Provider{ID: "mock", Name: "Mock", BaseURL: srv.URL, RequiresKey: false})
	runtime.Models.AddModel(&ai.Model{
		ID: "tiny", API: ai.APIOpenAICompletions, Provider: "mock", BaseURL: srv.URL,
		ContextWindow: 100, MaxTokens: 64,
	})
	model, _, err := runtime.ResolveModel("mock/tiny")
	if err != nil {
		t.Fatalf("resolve model: %v", err)
	}

	compactionCfg := compaction.DefaultCompactionSettings()
	compactionCfg.KeepRecentTokens = 10

	sess, err := NewAgentSession(AgentSessionOptions{
		Cwd:            dir,
		Model:          model,
		SessionManager: manager,
		ModelRuntime:   runtime,
		Compaction:     &compactionCfg,
	})
	if err != nil {
		t.Fatalf("new session: %v", err)
	}

	// 末尾是溢出错误消息，触发 overflow 分支
	var msgs []*ai.Message
	for i := range 5 {
		msg := &ai.Message{Role: ai.RoleUser,
			Content: []ai.ContentBlock{ai.TextBlock(strings.Repeat("m", 40))}, Timestamp: int64(i)}
		if i == 4 {
			msg.Role = ai.RoleAssistant
			msg.StopReason = ai.StopReasonError
			msg.Usage = &ai.Usage{TotalTokens: 500}
		}
		if err := sess.Session.AppendMessage(msg); err != nil {
			t.Fatalf("append: %v", err)
		}
		msgs = append(msgs, msg)
	}
	sess.Agent.SetMessages(msgs)

	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sess.checkCompaction()
		}()
	}
	wg.Wait()
	sess.WaitForIdle()

	loaded, err := manager.LoadSession(sess.Session.FilePath)
	if err != nil {
		t.Fatalf("load session: %v", err)
	}
	compactions := 0
	for _, e := range loaded.Entries {
		if e.Type == session.EntryCompaction {
			compactions++
		}
	}
	if compactions == 0 {
		t.Fatalf("no compaction entry persisted")
	}
}
