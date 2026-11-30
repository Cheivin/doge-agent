package prompts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cheivin/doge-agent/lib/loop/agent"
)

func TestBuildSystemPrompt(t *testing.T) {
	projectCtx := "# AGENTS\nAlways use tabs.\n"

	prompt := BuildSystemPrompt(SystemPromptOptions{
		Tools: []*agent.AgentTool{{
			Name: "read", Label: "Read", Description: "Read a file",
		}},
		ProjectContext: projectCtx,
		Cwd:            "/tmp/proj",
	})
	if !strings.Contains(prompt, "agent harness") {
		t.Errorf("missing default template: %q", prompt)
	}
	if !strings.Contains(prompt, "Operating rules") || !strings.Contains(prompt, "Lead with the outcome") {
		t.Errorf("missing harness operating guide: %q", prompt)
	}
	if !strings.Contains(prompt, "Available tools:") || !strings.Contains(prompt, "- read:") {
		t.Errorf("missing tools list: %q", prompt)
	}
	if !strings.Contains(prompt, "<project_context>") || !strings.Contains(prompt, "Always use tabs") {
		t.Errorf("missing project context: %q", prompt)
	}
	if !strings.Contains(prompt, "Current working directory: /tmp/proj") {
		t.Errorf("missing cwd: %q", prompt)
	}
	if !strings.Contains(prompt, "Platform:") {
		t.Errorf("missing platform line: %q", prompt)
	}
	if !strings.Contains(prompt, "Current date: ") {
		t.Errorf("missing current date: %q", prompt)
	}
}

// TestProductName 产品名进默认模板；缺省为中性文案。
func TestProductName(t *testing.T) {
	with := BuildSystemPrompt(SystemPromptOptions{Product: "doge", Cwd: "/tmp"})
	if !strings.Contains(with, "operating inside doge") {
		t.Fatalf("product name missing: %q", with[:200])
	}
	neutral := BuildSystemPrompt(SystemPromptOptions{Cwd: "/tmp"})
	if strings.Contains(neutral, "doge") {
		t.Fatalf("neutral prompt should not name a product: %q", neutral[:200])
	}
}

func TestCustomSystemPrompt(t *testing.T) {
	prompt := BuildSystemPrompt(SystemPromptOptions{
		CustomPrompt: "You are my private assistant.",
		Cwd:          "/tmp",
	})
	if !strings.Contains(prompt, "private assistant") {
		t.Errorf("custom prompt missing: %q", prompt)
	}
	if strings.Contains(prompt, "Available tools:") {
		t.Errorf("default tool list should be omitted for custom prompts: %q", prompt)
	}
}

func TestLoadProjectContext(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("project rules"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := LoadProjectContext(dir); !strings.Contains(got, "project rules") {
		t.Errorf("project context = %q", got)
	}
	if got := LoadProjectContext(t.TempDir()); got != "" {
		t.Errorf("empty dir context = %q", got)
	}
}

func TestExpandPromptTemplate(t *testing.T) {
	tmpl := PromptTemplate{Content: "Fix $1 with $@ and ${2:-default} and ${@:2}"}
	got := ExpandPromptTemplate(tmpl, "alpha beta gamma")
	if got != "Fix alpha with alpha beta gamma and beta and beta gamma" {
		t.Errorf("expand = %q", got)
	}
	got = ExpandPromptTemplate(PromptTemplate{Content: "no args: ${1:-fallback}"}, "")
	if got != "no args: fallback" {
		t.Errorf("default arg = %q", got)
	}
}

// TestGlobalContextLayering 全局指令块存在且排在项目上下文之前（全局管
// "我是谁、在什么环境"，项目可覆盖细节约定）
func TestGlobalContextLayering(t *testing.T) {
	prompt := BuildSystemPrompt(SystemPromptOptions{
		GlobalContext:  "# 全局人设\n中文回复，谨慎删除。",
		ProjectContext: "# 项目约定\n用 tab 缩进。",
		Cwd:            "/tmp/proj",
	})
	if !strings.Contains(prompt, "<user_instructions>") || !strings.Contains(prompt, "全局人设") {
		t.Errorf("missing global context: %q", prompt)
	}
	if strings.Index(prompt, "<user_instructions>") > strings.Index(prompt, "<project_context>") {
		t.Errorf("global context must precede project context")
	}
}
