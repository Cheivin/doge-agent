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
	"github.com/Cheivin/doge-agent/skills"
)

func TestLoadSkills(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "my-skill"), 0o755)
	content := "---\nname: my-skill\ndescription: Does things\n---\n# Skill instructions\nDo X.\n"
	if err := os.WriteFile(filepath.Join(dir, "my-skill", "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	// A plain .md in the root is also a skill.
	os.WriteFile(filepath.Join(dir, "other.md"), []byte("---\ndescription: Another\n---\nDo Y.\n"), 0o644)
	// Invalid skill (no description) is dropped.
	os.WriteFile(filepath.Join(dir, "bad.md"), []byte("no frontmatter\n"), 0o644)

	loaded := skills.LoadSkills(dir)
	if len(loaded) != 2 {
		t.Fatalf("skills = %d, want 2", len(loaded))
	}
	byName := map[string]skills.Skill{}
	for _, s := range loaded {
		byName[s.Name] = s
	}
	if s, ok := byName["my-skill"]; !ok || !strings.Contains(s.Content, "Do X") || s.Description != "Does things" {
		t.Errorf("my-skill = %+v", byName["my-skill"])
	}
	if _, ok := byName["other"]; !ok {
		t.Errorf("other.md skill missing: %v", byName)
	}
	if _, ok := byName["bad"]; ok {
		t.Error("invalid skill should be dropped")
	}

	// Model-visible formatting.
	formatted := skills.FormatSkillsForPrompt(loaded)
	if !strings.Contains(formatted, "<available_skills>") || !strings.Contains(formatted, "<skill><name>my-skill</name>") {
		t.Errorf("format = %q", formatted)
	}

	// Skill command expansion.
	expanded := skills.ExpandSkillCommand(loaded, "/skill:my-skill do it now")
	if !strings.Contains(expanded, `<skill name="my-skill"`) || !strings.Contains(expanded, "do it now") {
		t.Errorf("expand = %q", expanded)
	}
	if got := skills.ExpandSkillCommand(loaded, "/skill:nope x"); got != "/skill:nope x" {
		t.Errorf("unknown skill should pass through: %q", got)
	}
}

// TestLoadGlobalContext 全局指令文件读取（DOGE_CODING_AGENT_DIR 隔离），
// ReloadConfig 后改动生效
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
