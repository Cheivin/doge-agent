package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/Cheivin/agentkit/loop/agent"
	"github.com/Cheivin/agentkit/loop/ai"
	"github.com/Cheivin/agentkit/permissions"
	"github.com/Cheivin/doge-agent/harness"
)

// newWSClient spins up the hub behind an httptest server and dials it.
func newWSClient(t *testing.T, h *Hub) (*websocket.Conn, *httptest.Server, context.Context) {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(h.serveWS))
	t.Cleanup(ts.Close)
	wsURL := "ws" + ts.URL[4:] + "/ws"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { conn.Close(websocket.StatusNormalClosure, "") })
	return conn, ts, ctx
}

func readJSON(t *testing.T, ctx context.Context, conn *websocket.Conn) map[string]any {
	t.Helper()
	_, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return mustJSON(t, data)
}

func mustJSON(t *testing.T, data []byte) map[string]any {
	t.Helper()
	m := map[string]any{}
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("unmarshal %q: %v", data, err)
	}
	return m
}

func TestBroadcastToClient(t *testing.T) {
	h := newHub()
	h.SetSnapshot(func(string) ([]byte, error) { return []byte(`{"type":"hi"}`), nil })
	conn, _, ctx := newWSClient(t, h)

	// Wait for the registration snapshot to guarantee the client is in.
	if m := readJSON(t, ctx, conn); m["type"] != "hi" {
		t.Fatalf("first frame = %#v", m)
	}

	ev := harness.SessionEvent{AgentEvent: agent.AgentEvent{
		Type:    agent.EventMessageUpdate,
		Message: &ai.Message{Role: ai.RoleAssistant, Content: []ai.ContentBlock{ai.TextBlock("hey")}},
	}}
	if err := h.AgentListener(ev); err != nil {
		t.Fatal(err)
	}
	m := readJSON(t, ctx, conn)
	if m["type"] != "message_update" {
		t.Fatalf("broadcast type = %#v", m)
	}
}

func TestAskFlow(t *testing.T) {
	h := newHub()
	h.SetSnapshot(func(string) ([]byte, error) { return []byte(`{"type":"hi"}`), nil })
	conn, _, ctx := newWSClient(t, h)
	readJSON(t, ctx, conn) // registration snapshot

	req := permissions.AskRequest{Kind: "bash", ToolName: "bash", Command: "rm -rf /tmp/x"}
	type result struct {
		resp permissions.AskResponse
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		resp, err := h.Ask(req)
		ch <- result{resp, err}
	}()

	m := readJSON(t, ctx, conn)
	if m["type"] != "permission_ask" {
		t.Fatalf("ask frame = %#v", m)
	}
	id, _ := m["id"].(string)
	if id == "" {
		t.Fatalf("no ask id: %#v", m)
	}

	err := conn.Write(ctx, websocket.MessageText, []byte(
		`{"type":"permission_response","id":"`+id+`","response":{"allowOnce":true}}`))
	if err != nil {
		t.Fatal(err)
	}

	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("Ask error: %v", r.err)
		}
		if !r.resp.AllowOnce {
			t.Fatalf("response = %+v", r.resp)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Ask did not return")
	}
}

func TestAskNoClientsDenies(t *testing.T) {
	h := newHub()
	resp, err := h.Ask(permissions.AskRequest{Kind: "bash", ToolName: "bash"})
	if err == nil {
		t.Fatal("expected error with zero clients")
	}
	if !resp.Deny {
		t.Fatalf("expected deny, got %+v", resp)
	}
}

// TestSlowClientDisconnected ensures a client that cannot keep up is dropped
// (never blocking the event source), exercising the white-box path.
func TestSlowClientDisconnected(t *testing.T) {
	h := newHub()
	c := &client{send: make(chan []byte, clientBuffer)}
	h.mu.Lock()
	h.clients[c] = struct{}{}
	h.mu.Unlock()

	// Overflow the send buffer: more frames than the channel holds.
	for i := 0; i < clientBuffer+10; i++ {
		h.broadcast([]byte(`{"type":"x"}`))
	}

	h.mu.Lock()
	_, ok := h.clients[c]
	h.mu.Unlock()
	if ok {
		t.Fatal("slow client was not disconnected")
	}
	// Drain the buffered frames, then the channel must be closed.
	discarded := 0
	for {
		if _, ok := <-c.send; !ok {
			break
		}
		discarded++
		if discarded > clientBuffer+20 {
			t.Fatal("channel never closed after drop")
		}
	}
}

// TestDropNotifiesWindowChange: 慢客户端被丢弃导致窗口归零时必须通知
// windowChange(0)，否则窗口停在 interactive，写权探针与权限询问会一直
// 以为有人在场
func TestDropNotifiesWindowChange(t *testing.T) {
	for _, tc := range []struct {
		name string
		send func(h *Hub, data []byte)
	}{
		{"broadcastTo", func(h *Hub, data []byte) { h.broadcastTo("winA", data) }},
		{"broadcast", func(h *Hub, data []byte) { h.broadcast(data) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHub()
			var mu sync.Mutex
			seen := map[string]int{}
			h.SetWindowChange(func(id string, n int) {
				mu.Lock()
				seen[id] = n
				mu.Unlock()
			})

			c := &client{windowID: "winA", send: make(chan []byte, 1), done: make(chan struct{})}
			h.addClient(c)

			tc.send(h, []byte(`{"type":"x"}`)) // 填满缓冲
			tc.send(h, []byte(`{"type":"y"}`)) // 满 → 丢弃

			mu.Lock()
			n, ok := seen["winA"]
			mu.Unlock()
			if !ok || n != 0 {
				t.Fatalf("windowChange(winA) = %d (notified=%v), want 0", n, ok)
			}
			if got := h.windowConns("winA"); got != 0 {
				t.Fatalf("windowConns = %d, want 0", got)
			}
		})
	}
}

// TestEnqueueAfterDropNoPanic: 客户端已被判落后关闭 send 通道后，
// 注册快照的 enqueue 不能再往里发（send on closed channel 会 panic）
func TestEnqueueAfterDropNoPanic(t *testing.T) {
	h := newHub()
	c := &client{windowID: "winA", send: make(chan []byte, 1), done: make(chan struct{})}
	h.addClient(c)

	h.broadcastTo("winA", []byte(`{"type":"x"}`))
	h.broadcastTo("winA", []byte(`{"type":"y"}`)) // 丢弃并关闭 send

	h.enqueue(c, []byte(`{"type":"snapshot"}`)) // 不得 panic
	if got := h.windowConns("winA"); got != 0 {
		t.Fatalf("windowConns = %d, want 0", got)
	}
}

// TestAskIsolatedPerWindow: 权限询问只进本窗口——别的窗口收不到帧、答不了，
// 重放快照里也不出现（否则无人值守窗口的会话命令会被别的窗口看到并批准）
func TestAskIsolatedPerWindow(t *testing.T) {
	h := newHub()
	a := &client{windowID: "winA", send: make(chan []byte, 8), done: make(chan struct{})}
	b := &client{windowID: "winB", send: make(chan []byte, 8), done: make(chan struct{})}
	h.addClient(a)
	h.addClient(b)

	type result struct {
		resp permissions.AskResponse
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		resp, err := windowAsk{hub: h, windowID: "winA"}.Ask(permissions.AskRequest{
			Kind: "bash", ToolName: "bash", Command: "rm -rf /tmp/x",
		})
		ch <- result{resp, err}
	}()

	var id string
	select {
	case data := <-a.send:
		m := mustJSON(t, data)
		if m["type"] != "permission_ask" {
			t.Fatalf("winA frame = %#v", m)
		}
		id, _ = m["id"].(string)
	case <-time.After(2 * time.Second):
		t.Fatal("winA never got the ask frame")
	}
	select {
	case data := <-b.send:
		t.Fatalf("winB leaked ask frame: %s", data)
	default:
	}

	if frames := h.pendingAskFrames("winB"); len(frames) != 0 {
		t.Fatalf("winB snapshot leaked %d pending asks: %#v", len(frames), frames)
	}
	if frames := h.pendingAskFrames("winA"); len(frames) != 1 {
		t.Fatalf("winA pending asks = %d, want 1", len(frames))
	}

	if h.answerPermission(id, "winB", permissions.AskResponse{AllowOnce: true}) {
		t.Fatal("winB must not answer winA's ask")
	}
	if !h.answerPermission(id, "winA", permissions.AskResponse{AllowOnce: true}) {
		t.Fatal("winA should answer its own ask")
	}
	select {
	case r := <-ch:
		if r.err != nil || !r.resp.AllowOnce {
			t.Fatalf("ask result = %+v", r)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Ask did not return")
	}
}

// TestAskHeadlessWindowDenies: 本窗口无人在线即拒绝，不把询问广播给别的窗口
func TestAskHeadlessWindowDenies(t *testing.T) {
	h := newHub()
	h.addClient(&client{windowID: "winB", send: make(chan []byte, 8), done: make(chan struct{})})

	resp, err := windowAsk{hub: h, windowID: "winA"}.Ask(permissions.AskRequest{Kind: "bash", ToolName: "bash"})
	if err == nil {
		t.Fatal("expected error for a window with no clients")
	}
	if !resp.Deny {
		t.Fatalf("expected deny, got %+v", resp)
	}
}

// TestAgentListenerIsNonBlocking: a full client buffer must not stall
// AgentListener (used by the synchronous agent loop).
func TestAgentListenerNonBlocking(t *testing.T) {
	h := newHub()
	c := &client{send: make(chan []byte, 4)}
	h.mu.Lock()
	h.clients[c] = struct{}{}
	h.mu.Unlock()

	done := make(chan struct{})
	go func() {
		for i := 0; i < 100; i++ {
			_ = h.AgentListener(harness.SessionEvent{AgentEvent: agent.AgentEvent{Type: agent.EventTurnStart}})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("AgentListener blocked on a full buffer")
	}
}
