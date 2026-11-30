package agent

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Cheivin/doge-agent/lib/loop/ai"
)

// TestBuiltinRequestLayer: 不注入 StreamFn 时，loop 默认走内置请求层
// （OpenAI Chat Completions 适配器 + 真 HTTP 请求），密钥经 GetAPIKey 注入。
func TestBuiltinRequestLayer(t *testing.T) {
	var gotAuth, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		buf := make([]byte, 1024)
		n, _ := r.Body.Read(buf)
		gotBody = string(buf[:n])
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"builtin-ok\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	model := &ai.Model{ID: "m", API: ai.APIOpenAICompletions, Provider: "p", BaseURL: srv.URL}
	a := NewAgent(AgentOptions{
		Model:     model,
		GetAPIKey: func(provider string) string { return "sk-builtin" },
	})
	if err := a.Prompt("hi"); err != nil {
		t.Fatal(err)
	}
	a.WaitForIdle()

	msgs := a.State().Messages
	last := msgs[len(msgs)-1]
	if last.Role != ai.RoleAssistant || !strings.Contains(last.Text(), "builtin-ok") {
		t.Fatalf("builtin stream reply = %+v", last)
	}
	if gotAuth != "Bearer sk-builtin" {
		t.Fatalf("authorization = %q", gotAuth)
	}
	if !strings.Contains(gotBody, `"messages"`) {
		t.Fatalf("request body = %q", gotBody)
	}
}
