package harness

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cheivin/doge-agent/ai"
	"github.com/Cheivin/doge-agent/models"
	"github.com/Cheivin/doge-agent/session"
	"github.com/Cheivin/doge-agent/skills"
)

func testSkillDir(t *testing.T) (string, []skills.Skill) {
	t.Helper()
	dir := t.TempDir()
	root := filepath.Join(dir, ".doge", "skills")
	os.MkdirAll(filepath.Join(root, "demo"), 0o755)
	os.WriteFile(filepath.Join(root, "demo", "SKILL.md"),
		[]byte("---\nname: demo\ndescription: A demo skill\n---\n# Demo\nDo the thing.\n"), 0o644)
	os.MkdirAll(filepath.Join(root, "secret"), 0o755)
	os.WriteFile(filepath.Join(root, "secret", "SKILL.md"),
		[]byte("---\nname: secret\ndescription: User-only skill\ndisable-model-invocation: true\n---\n# Secret\nUser only.\n"), 0o644)
	return dir, skills.LoadSkills(root)
}

func TestAgentSessionSkillBlockInjection(t *testing.T) {
	dir, loaded := testSkillDir(t)
	sessionDir := filepath.Join(dir, "sessions")
	manager := session.NewSessionManager(sessionDir)

	call := 0
	srv := startCompletionsServer(t, func(req map[string]any) []string {
		call++
		if call == 1 {
			return []string{
				`{"choices":[{"delta":{"content":"I will use the skill: <skill name=\"demo\" location=\"/x\"/>"}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
				`{"choices":[],"usage":{"prompt_tokens":5,"completion_tokens":5,"total_tokens":10}}`,
				`[DONE]`,
			}
		}
		return []string{
			`{"choices":[{"delta":{"content":"Done per the skill."}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
			`{"choices":[],"usage":{"prompt_tokens":8,"completion_tokens":3,"total_tokens":11}}`,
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
	settings, err := LoadSettings(filepath.Join(dir, "settings.json"), filepath.Join(dir, "proj", ".doge", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}

	sess, err := NewAgentSession(AgentSessionOptions{
		Cwd:            dir,
		Model:          model,
		SessionManager: manager,
		Settings:       settings,
		ModelRuntime:   runtime,
		Skills:         loaded,
	})
	if err != nil {
		t.Fatalf("new session: %v", err)
	}

	if err := sess.Prompt("use the skill"); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	sess.WaitForIdle()

	messages := sess.CurrentMessages()
	// user, assistant(block), user(skill content), assistant(done).
	if len(messages) != 4 {
		t.Fatalf("messages = %d: %+v", len(messages), messages)
	}
	if messages[2].Role != ai.RoleUser || !strings.Contains(messages[2].Text(), "Do the thing.") {
		t.Errorf("skill content not injected as user message: %+v", messages[2])
	}
	if messages[3].Text() != "Done per the skill." {
		t.Errorf("final text = %q", messages[3].Text())
	}
}

// TestSkillToolRegistered verifies the skill tool lands in the session toolset
// when skills are configured, and is absent otherwise.

func TestSkillToolRegistered(t *testing.T) {
	dir, loaded := testSkillDir(t)
	sessionDir := filepath.Join(dir, "sessions")
	manager := session.NewSessionManager(sessionDir)

	srv := startCompletionsServer(t, func(req map[string]any) []string {
		return []string{
			`{"choices":[{"delta":{"content":"ok"}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
			`{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`,
			`[DONE]`,
		}
	})
	defer srv.Close()
	auth := models.LoadAuthStore(filepath.Join(dir, "auth.json"))
	runtime := models.NewModelRuntime(auth)
	runtime.Models.AddProvider(&ai.Provider{ID: "mock", Name: "Mock", BaseURL: srv.URL, RequiresKey: false})
	runtime.Models.AddModel(&ai.Model{ID: "m", API: ai.APIOpenAICompletions, Provider: "mock", BaseURL: srv.URL, ContextWindow: 100000, MaxTokens: 4096})
	model, _, err := runtime.ResolveModel("mock/m")
	if err != nil {
		t.Fatal(err)
	}
	settings, _ := LoadSettings(filepath.Join(dir, "settings.json"), filepath.Join(dir, "proj", ".doge", "settings.json"))

	sess, err := NewAgentSession(AgentSessionOptions{
		Cwd: dir, Model: model, SessionManager: manager, Settings: settings, ModelRuntime: runtime, Skills: loaded,
	})
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	hasSkill := false
	for _, tl := range sess.Agent.State().Tools {
		if tl.Name == "skill" {
			hasSkill = true
		}
	}
	if !hasSkill {
		t.Error("skill tool not registered when skills are present")
	}

	sess2, err := NewAgentSession(AgentSessionOptions{
		Cwd: dir, Model: model, SessionManager: manager, Settings: settings, ModelRuntime: runtime,
	})
	if err != nil {
		t.Fatalf("new session (no skills): %v", err)
	}
	for _, tl := range sess2.Agent.State().Tools {
		if tl.Name == "skill" {
			t.Error("skill tool registered without skills")
		}
	}
}
