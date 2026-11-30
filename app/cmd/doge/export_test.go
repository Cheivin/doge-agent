package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cheivin/doge-agent/components/session"
	"github.com/Cheivin/doge-agent/loop/ai"
)

func TestExportToHTML(t *testing.T) {
	dir := t.TempDir()
	m := session.NewSessionManager(filepath.Join(dir, "sessions"))
	s, err := m.CreateSession("/proj")
	if err != nil {
		t.Fatal(err)
	}
	_ = s.AppendMessage(ai.NewUserTextMessage("hello"))
	_ = s.AppendMessage(&ai.Message{Role: ai.RoleAssistant, StopReason: ai.StopReasonStop,
		Content: []ai.ContentBlock{ai.TextBlock("hi <there> & more")}})

	outPath := filepath.Join(dir, "session.html")
	if err := ExportToHTML(s, outPath); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	html := string(data)
	if !strings.Contains(html, "<html>") || !strings.Contains(html, "hi &lt;there&gt;") {
		t.Errorf("html = %q", html[:200])
	}
	if !strings.Contains(html, "/proj") {
		t.Errorf("cwd missing from html")
	}
}
