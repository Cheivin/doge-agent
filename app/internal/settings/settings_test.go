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
