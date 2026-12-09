package harness

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cheivin/agentkit/advisor"
	"github.com/Cheivin/agentkit/loop/agent"
	"github.com/Cheivin/agentkit/loop/ai"
	"github.com/Cheivin/agentkit/session"
)

// assistantCall 返回带工具调用的助手消息
func assistantCall(id, name string, args map[string]any, at int64) *ai.Message {
	return &ai.Message{
		Role:      ai.RoleAssistant,
		Content:   []ai.ContentBlock{ai.ToolCallBlock(id, name, args)},
		Timestamp: at,
	}
}

// toolResultOf 返回工具结果消息
func toolResultOf(id, name, text string, details any, isError bool, at int64) *ai.Message {
	return &ai.Message{
		Role:       ai.RoleToolResult,
		ToolCallID: id,
		ToolName:   name,
		Content:    []ai.ContentBlock{ai.TextBlock(text)},
		Details:    details,
		IsError:    isError,
		Timestamp:  at,
	}
}

// newEvidenceSession 建一个落盘会话并写入消息
func newEvidenceSession(t *testing.T, msgs ...*ai.Message) *session.Session {
	t.Helper()
	dir := t.TempDir()
	manager := session.NewSessionManager(filepath.Join(dir, "sessions"))
	sess, err := manager.CreateSession(dir)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	for _, m := range msgs {
		if err := sess.AppendMessage(m); err != nil {
			t.Fatalf("append message: %v", err)
		}
	}
	return sess
}

func TestReadEvidencePairsCallsAndResults(t *testing.T) {
	sess := newEvidenceSession(t,
		ai.NewUserTextMessage("fix it"),
		assistantCall("c1", "write", map[string]any{"path": "a.go", "content": "package a\n"}, 100),
		toolResultOf("c1", "write", "Successfully wrote 10 bytes to a.go", nil, false, 110),
		assistantCall("c2", "edit", map[string]any{"path": "a.go"}, 200),
		toolResultOf("c2", "edit", "Edited a.go", map[string]any{"diff": "--- a.go\n+++ a.go\n+added\n"}, false, 210),
		assistantCall("c3", "bash", map[string]any{"command": "go test ./..."}, 300),
		toolResultOf("c3", "bash", "ok\tall tests passed", nil, false, 310),
	)

	ev, err := ReadEvidence(sess.FilePath, EvidenceOptions{})
	if err != nil {
		t.Fatalf("read evidence: %v", err)
	}
	if len(ev.Files) != 1 {
		t.Fatalf("expected 1 file, got %d", len(ev.Files))
	}
	fc := ev.Files[0]
	if fc.Path != "a.go" || fc.Edits != 1 || fc.Rewrites != 1 || fc.Bytes != len("package a\n") {
		t.Fatalf("unexpected file change %+v", fc)
	}
	if !strings.Contains(fc.Diff, "+added") {
		t.Fatalf("edit diff must come from the tool result details, got %q", fc.Diff)
	}
	if len(ev.Commands) != 1 || ev.Commands[0].Command != "go test ./..." {
		t.Fatalf("unexpected commands %+v", ev.Commands)
	}
	if !strings.Contains(ev.Commands[0].Output, "all tests passed") {
		t.Fatalf("command output must be captured, got %q", ev.Commands[0].Output)
	}

	text := ev.Render(EvidenceOptions{})
	for _, want := range []string{"<change_ledger>", "a.go", "1 edit(s)", "whole-file rewrite", "<recent_commands>", "$ go test ./..."} {
		if !strings.Contains(text, want) {
			t.Fatalf("rendered evidence missing %q:\n%s", want, text)
		}
	}
}

func TestReadEvidenceAnnotatesOpaqueRewrites(t *testing.T) {
	// 只有 write 没有 edit 的文件，台账给不出内容，必须标注这个缺口
	sess := newEvidenceSession(t,
		assistantCall("c1", "write", map[string]any{"path": "new.go", "content": "package a\n"}, 100),
		toolResultOf("c1", "write", "Successfully wrote 10 bytes to new.go", nil, false, 110),
	)
	ev, err := ReadEvidence(sess.FilePath, EvidenceOptions{})
	if err != nil {
		t.Fatalf("read evidence: %v", err)
	}
	found := false
	for _, n := range ev.Notes {
		if strings.Contains(n, "shows their size only") {
			found = true
		}
	}
	if !found {
		t.Fatalf("opaque rewrite must be annotated, got %v", ev.Notes)
	}
}

func TestReadEvidenceSurvivesCompaction(t *testing.T) {
	early := assistantCall("c1", "edit", map[string]any{"path": "early.go"}, 100)
	earlyResult := toolResultOf("c1", "edit", "Edited early.go", map[string]any{"diff": "+early change\n"}, false, 110)
	kept := ai.NewUserTextMessage("later work")
	kept.Timestamp = 200
	late := assistantCall("c2", "edit", map[string]any{"path": "late.go"}, 300)
	lateResult := toolResultOf("c2", "edit", "Edited late.go", map[string]any{"diff": "+late change\n"}, false, 310)

	sess := newEvidenceSession(t, early, earlyResult, kept, late, lateResult)
	// 压缩：只保留 kept 之后的条目，early 两条被摘要掉
	if err := sess.AppendCustomEntry(&session.SessionEntry{
		Type:             session.EntryCompaction,
		Summary:          "earlier work summarized",
		FirstKeptEntryID: keptEntryID(t, sess),
	}); err != nil {
		t.Fatalf("append compaction: %v", err)
	}

	// 对照：上下文里已经没有早期改动
	for _, e := range sess.ContextEntries() {
		if e.Message != nil && e.Message == early {
			t.Fatalf("test setup: early entry should be compacted out of the context")
		}
	}

	ev, err := ReadEvidence(sess.FilePath, EvidenceOptions{})
	if err != nil {
		t.Fatalf("read evidence: %v", err)
	}
	paths := map[string]bool{}
	for _, fc := range ev.Files {
		paths[fc.Path] = true
	}
	if !paths["early.go"] || !paths["late.go"] {
		t.Fatalf("ledger must survive compaction, got %v", paths)
	}
}

// keptEntryID 找到第三条消息（kept）的条目 id
func keptEntryID(t *testing.T, sess *session.Session) string {
	t.Helper()
	for _, e := range sess.Entries {
		if e.Message != nil && e.Message.Role == ai.RoleUser && e.Message.Text() == "later work" {
			return e.ID
		}
	}
	t.Fatalf("kept entry not found")
	return ""
}

func TestReadEvidenceOmitsAndAnnotates(t *testing.T) {
	var msgs []*ai.Message
	for i, name := range []string{"a.go", "b.go", "c.go"} {
		id := "c" + string(rune('1'+i))
		at := int64(100 * (i + 1))
		msgs = append(msgs,
			assistantCall(id, "edit", map[string]any{"path": name}, at),
			toolResultOf(id, "edit", "Edited "+name, map[string]any{"diff": "+x\n"}, false, at+10),
		)
	}
	sess := newEvidenceSession(t, msgs...)

	ev, err := ReadEvidence(sess.FilePath, EvidenceOptions{MaxFiles: 2})
	if err != nil {
		t.Fatalf("read evidence: %v", err)
	}
	if len(ev.Files) != 2 {
		t.Fatalf("expected 2 files, got %d", len(ev.Files))
	}
	// 按最后改动时间倒序：最新的是 c.go
	if ev.Files[0].Path != "c.go" || ev.Files[1].Path != "b.go" {
		t.Fatalf("files must be ordered newest first, got %+v", ev.Files)
	}
	if len(ev.Notes) == 0 || !strings.Contains(ev.Notes[0], "1 older ones were omitted") {
		t.Fatalf("omission must be annotated, got %v", ev.Notes)
	}
}

func TestEvidenceMaterialAppendsAndMergesNotes(t *testing.T) {
	sess := newEvidenceSession(t,
		assistantCall("c1", "bash", map[string]any{"command": "make test"}, 100),
		toolResultOf("c1", "bash", "FAIL\tboom", nil, true, 110),
	)
	base := func(context.Context, *agent.AgentContext) ([]*ai.Message, []string) {
		return []*ai.Message{{Role: ai.RoleUser, Content: []ai.ContentBlock{ai.TextBlock("transcript")}}},
			[]string{"base note"}
	}

	msgs, notes := EvidenceMaterial(base, sess.FilePath, EvidenceOptions{})(
		context.Background(), &agent.AgentContext{})
	if len(msgs) != 2 {
		t.Fatalf("evidence must be appended after the base material, got %d messages", len(msgs))
	}
	text := msgs[1].Text()
	if !strings.Contains(text, "<recent_commands>") || !strings.Contains(text, "make test") {
		t.Fatalf("evidence message missing command ledger:\n%s", text)
	}
	if !strings.Contains(text, "[reported an error]") {
		t.Fatalf("failed command must be marked:\n%s", text)
	}
	if len(notes) == 0 || notes[0] != "base note" {
		t.Fatalf("base notes must be preserved, got %v", notes)
	}
}

func TestEvidenceMaterialDegradesWithoutFile(t *testing.T) {
	base := func(context.Context, *agent.AgentContext) ([]*ai.Message, []string) {
		return []*ai.Message{{Role: ai.RoleUser, Content: []ai.ContentBlock{ai.TextBlock("transcript")}}}, nil
	}
	msgs, notes := EvidenceMaterial(base, filepath.Join(t.TempDir(), "missing.jsonl"), EvidenceOptions{})(
		context.Background(), &agent.AgentContext{})
	if len(msgs) != 1 {
		t.Fatalf("must fall back to the base material, got %d messages", len(msgs))
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "change ledger is unavailable") {
		t.Fatalf("degradation must be annotated, got %v", notes)
	}
}

func TestEvidenceMaterialKeepsAdvisorTailLast(t *testing.T) {
	// 证据包必须排在 advisor 自己追加的请求尾巴之前，尾巴才是最后一条
	sess := newEvidenceSession(t,
		assistantCall("c1", "edit", map[string]any{"path": "a.go"}, 100),
		toolResultOf("c1", "edit", "Edited a.go", map[string]any{"diff": "+x\n"}, false, 110),
	)
	material := EvidenceMaterial(advisor.DefaultMaterial(nil, 0), sess.FilePath, EvidenceOptions{})
	msgs, _ := material(context.Background(), &agent.AgentContext{
		Messages: []*ai.Message{ai.NewUserTextMessage("hi")},
	})
	if len(msgs) < 2 {
		t.Fatalf("expected transcript + evidence, got %d", len(msgs))
	}
	if !strings.Contains(msgs[len(msgs)-1].Text(), "<change_ledger>") {
		t.Fatalf("evidence must be the last material message")
	}
}
