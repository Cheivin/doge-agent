package harness

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cheivin/doge-agent/components/models"
	"github.com/Cheivin/doge-agent/components/session"
	"github.com/Cheivin/doge-agent/components/skills"
)

// TestDisabledSkillsFiltered 禁用技能在会话加载与热重载时都被剔除，
// 宿主通过 DisabledSkills 回调提供禁用集合（热重载时重问）。
func TestDisabledSkillsFiltered(t *testing.T) {
	dir := t.TempDir()
	agentDir := filepath.Join(dir, "agent")
	skillsDir := filepath.Join(dir, "skills")
	for _, name := range []string{"demo", "live"} {
		seedSkillDir(t, filepath.Join(skillsDir, name), name, name+" skill")
	}

	disabled := map[string]bool{"demo": true}
	runtime := models.NewModelRuntime(models.LoadAuthStore(filepath.Join(agentDir, "auth.json")))
	sess, err := NewAgentSession(AgentSessionOptions{
		Cwd:            dir,
		Paths:          Paths{AgentDir: agentDir, ProjectDir: ".doge"},
		Skills:         skills.LoadSkills(skillsDir),
		SkillsDirs:     []string{skillsDir},
		SessionManager: session.NewSessionManager(filepath.Join(dir, "sessions")),
		ModelRuntime:   runtime,
		DisabledSkills: func() map[string]bool { return disabled },
	})
	if err != nil {
		t.Fatal(err)
	}
	if loaded := sess.loadedSkills(); len(loaded) != 1 || loaded[0].Name != "live" {
		t.Fatalf("loaded = %+v, want only live", loaded)
	}

	// 系统提示里不出现被禁技能
	if prompt := sess.buildSystemPrompt(""); strings.Contains(prompt, "demo skill") {
		t.Fatal("disabled skill leaked into the system prompt")
	}

	// 运行中停用 live，热重载后同样剔除
	disabled["live"] = true
	sess.reloadSkills()
	if loaded := sess.loadedSkills(); len(loaded) != 0 {
		t.Fatalf("loaded after reload = %+v", loaded)
	}
}

// TestSkillsInfoDisabled SkillsInfo 按宿主禁用集合标出 disabled
func TestSkillsInfoDisabled(t *testing.T) {
	sess := &AgentSession{
		Cwd:              t.TempDir(),
		skills:           []skills.Skill{{Name: "demo", Description: "demo skill"}, {Name: "live", Description: "live skill"}},
		disabledSkillsFn: func() map[string]bool { return map[string]bool{"demo": true} },
	}
	infos := sess.SkillsInfo()
	if len(infos) != 2 {
		t.Fatalf("infos = %+v", infos)
	}
	if infos[0].Name != "demo" || !infos[0].Disabled {
		t.Fatalf("demo info = %+v", infos[0])
	}
	if infos[1].Name != "live" || infos[1].Disabled {
		t.Fatalf("live info = %+v", infos[1])
	}
}

// seedSkillDir 写一个最小技能目录（测试用）
func seedSkillDir(t *testing.T, dir, name, description string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "---\nname: " + name + "\ndescription: " + description + "\n---\nbody"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
