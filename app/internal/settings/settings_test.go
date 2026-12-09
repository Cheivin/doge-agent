package settings

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSetSkillEnabled 全局启停技能往返：禁用去重追加、启用移除、落盘 settings.json
func TestSetSkillEnabled(t *testing.T) {
	dir := t.TempDir()
	global := filepath.Join(dir, "settings.json")

	if err := SetSkillEnabled(global, "demo", false); err != nil {
		t.Fatal(err)
	}
	// 重复禁用去重
	if err := SetSkillEnabled(global, "demo", false); err != nil {
		t.Fatal(err)
	}
	if set := DisabledSkillSet(global, ""); !set["demo"] {
		t.Fatalf("disabled set = %v", set)
	}
	data, err := os.ReadFile(global)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(data), "demo") != 1 {
		t.Fatalf("settings.json = %s", string(data))
	}

	if err := SetSkillEnabled(global, "demo", true); err != nil {
		t.Fatal(err)
	}
	if DisabledSkillSet(global, "")["demo"] {
		t.Fatal("demo still disabled after enable")
	}
}

// TestAdvisorSettingsModeAndDefaults 校验顾问模式归一化（含 proactive 兼容）与零值默认
func TestAdvisorSettingsModeAndDefaults(t *testing.T) {
	var nilCfg *AdvisorSettings
	if nilCfg.EffectiveMode() != "on-demand" || !nilCfg.EvidenceEnabled() {
		t.Fatalf("nil advisor settings defaults wrong")
	}
	cases := map[string]string{
		"":          "on-demand",
		"on-demand": "on-demand",
		"periodic":  "periodic",
		"proactive": "periodic",
		"PROACTIVE": "periodic",
		"unknown":   "on-demand",
	}
	for in, want := range cases {
		cfg := &AdvisorSettings{Mode: in}
		if got := cfg.EffectiveMode(); got != want {
			t.Fatalf("EffectiveMode(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestAdvisorSettingsFormAndDefaults 校验顾问形态归一化与 ③ 形态默认值
func TestAdvisorSettingsFormAndDefaults(t *testing.T) {
	var nilCfg *AdvisorSettings
	if nilCfg.EffectiveForm() != AdvisorFormEvidence {
		t.Fatalf("nil advisor settings must default to the evidence form")
	}
	cases := map[string]string{
		"":             AdvisorFormEvidence,
		"evidence":     AdvisorFormEvidence,
		"snapshot":     AdvisorFormSnapshot,
		"verifiable":   AdvisorFormVerifiable,
		" Verifiable ": AdvisorFormVerifiable,
		"unknown":      AdvisorFormEvidence,
	}
	for in, want := range cases {
		cfg := &AdvisorSettings{Form: in}
		if got := cfg.EffectiveForm(); got != want {
			t.Fatalf("EffectiveForm(%q) = %q, want %q", in, got, want)
		}
	}
}
