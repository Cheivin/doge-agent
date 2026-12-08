package web

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/Cheivin/agentkit/loop/ai"
	"github.com/Cheivin/doge-agent/app/internal/mesh"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/Cheivin/agentkit/permissions"
	"github.com/Cheivin/doge-agent/harness"
)

const (
	askTimeout   = 5 * time.Minute // mirrors the TUI's generous prompt budget
	clientBuffer = 512             // max queued broadcast frames per client
	maxInbound   = 1 << 20         // max inbound WS message size (1 MiB)
)

// 保活参数（atomic 便于测试注入短超时，writeLoop 运行中并发读取）；写超时
// 须大于正常帧的最大耗时
var (
	wsWriteTimeout atomic.Int64 // 单帧写超时（ns），默认 10s
	wsPingInterval atomic.Int64 // 保活 ping 周期（ns），默认 30s
)

const (
	defaultWriteTimeout = 10 * time.Second // 单帧写超时（对端停止读则写失败退出）
	defaultPingInterval = 30 * time.Second // 保活 ping 周期（探测无 close 帧的死连接）
)

func init() {
	wsWriteTimeout.Store(int64(defaultWriteTimeout))
	wsPingInterval.Store(int64(defaultPingInterval))
}

// pendingAsk 一条待应答的权限询问（快照重放需要原始请求）
type pendingAsk struct {
	req   permissions.AskRequest
	reply chan permissions.AskResponse
	// windowID 询问归属窗口；空表示无归属（广播给全部客户端）
	windowID string
}

// Hub manages WebSocket clients and routes agent events to them. Each client
// belongs to a window (its clientID); agent events are pushed only to the
// clients of the window whose session produced them (per-window session
// isolation). Session-list changes remain global; permission asks are scoped
// to the window whose session raised them.
//
// The event path must never stall the agent loop: listeners are invoked
// synchronously, so broadcast only enqueues to per-client buffered channels
// and disconnects clients that fall behind.
type Hub struct {
	mu      sync.Mutex
	clients map[*client]struct{}
	windows map[string]map[*client]struct{} // windowID → clients

	askMu    sync.Mutex
	asks     map[string]*pendingAsk
	serialID int64

	// snapshotFn builds the session_info frame a new client of a window needs
	// to rebuild its view (per window, so it reflects that window's session).
	snapshotFn func(windowID string) ([]byte, error)

	// windowChange is invoked with a window's connection count after any
	// connect/disconnect, so the server can sync that window's interactivity
	// kind (a connected browser means a human may answer).
	windowChange func(windowID string, n int)
}

// defaultWindowID is used for WebSocket connections that carry no client id
// (older clients / scripts): they attach to the shared-session window.
const defaultWindowID = "default"

// client is one connected WebSocket peer, bound to a window.
type client struct {
	conn      *websocket.Conn
	windowID  string
	send      chan []byte
	done      chan struct{}
	closeSend sync.Once
	closeDone sync.Once
}

func (c *client) markClosed() { c.closeSend.Do(func() { close(c.send) }) }

func newHub() *Hub {
	return &Hub{
		clients: map[*client]struct{}{},
		windows: map[string]map[*client]struct{}{},
		asks:    map[string]*pendingAsk{},
	}
}

// SetSnapshot installs the per-window frame builder for new connections.
func (h *Hub) SetSnapshot(fn func(windowID string) ([]byte, error)) { h.snapshotFn = fn }

// SetWindowChange installs a callback invoked (with that window's connection
// count) after every connect/disconnect of any window.
func (h *Hub) SetWindowChange(fn func(windowID string, n int)) {
	h.mu.Lock()
	h.windowChange = fn
	windows := make(map[string]int, len(h.windows))
	for id, cs := range h.windows {
		windows[id] = len(cs)
	}
	h.mu.Unlock()
	if fn != nil {
		for id, n := range windows {
			fn(id, n)
		}
	}
}

// addClient registers a client under its window.
func (h *Hub) addClient(c *client) {
	h.mu.Lock()
	h.clients[c] = struct{}{}
	cs := h.windows[c.windowID]
	if cs == nil {
		cs = map[*client]struct{}{}
		h.windows[c.windowID] = cs
	}
	cs[c] = struct{}{}
	n := len(cs)
	h.mu.Unlock()
	h.onWindowChange(c.windowID, n)
}

// onWindowChange reports a window's connection count to the install callback.
func (h *Hub) onWindowChange(windowID string, n int) {
	h.mu.Lock()
	fn := h.windowChange
	h.mu.Unlock()
	if fn != nil {
		fn(windowID, n)
	}
}

// windowConns 返回窗口当前活跃的 WebSocket 连接数（写权活跃度探针用）
func (h *Hub) windowConns(windowID string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.windows[windowID])
}

// AgentListener implements harness.SessionListener; it broadcasts to all
// connected clients without ever blocking the agent loop.
func (h *Hub) AgentListener(ev harness.SessionEvent) error {
	data, err := marshalAgentEvent(ev)
	if err != nil {
		return err
	}
	h.broadcast(data)
	return nil
}

// broadcast enqueues a frame to every client (session-list changes,
// permission asks); slow clients are disconnected rather than allowed to back
// up the queue.
func (h *Hub) broadcast(data []byte) {
	h.mu.Lock()
	changed := map[string]int{}
	for c := range h.clients {
		select {
		case c.send <- data:
		default:
			windowID, n := h.dropLocked(c)
			changed[windowID] = n
		}
	}
	h.mu.Unlock()
	h.notifyWindowChange(changed)
}

// broadcastTo enqueues a frame to the clients of one window only (per-window
// session events). Slow clients in that window are dropped, never blocking
// the agent loop.
func (h *Hub) broadcastTo(windowID string, data []byte) {
	h.mu.Lock()
	changed := map[string]int{}
	for c := range h.windows[windowID] {
		select {
		case c.send <- data:
		default:
			id, n := h.dropLocked(c)
			changed[id] = n
		}
	}
	h.mu.Unlock()
	h.notifyWindowChange(changed)
}

// dropLocked 摘掉一个跟不上队列的客户端，返回它所属窗口的剩余连接数。
// 调用方须持 h.mu；窗口归零时一并回收条目，避免残留空窗口
func (h *Hub) dropLocked(c *client) (string, int) {
	c.markClosed()
	delete(h.clients, c)
	cs := h.windows[c.windowID]
	delete(cs, c)
	n := len(cs)
	if n == 0 {
		delete(h.windows, c.windowID)
	}
	return c.windowID, n
}

// notifyWindowChange 锁外通知窗口连接数变化。慢客户端被丢弃也算一次断连：
// 窗口归零必须切回 headless，否则写权活跃度探针与权限询问会一直以为有人在场
func (h *Hub) notifyWindowChange(changed map[string]int) {
	for id, n := range changed {
		h.onWindowChange(id, n)
	}
}

// enqueue sends a frame to a single client without blocking. 持锁并先确认
// 客户端仍在册：它可能已被别的广播判为落后而关掉 send 通道，裸发会 panic
func (h *Hub) enqueue(c *client, data []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.clients[c]; !ok {
		return
	}
	select {
	case c.send <- data:
	default:
	}
}

// Ask broadcasts a permission prompt to every client and waits for the first
// response from any client. With no clients connected it denies immediately,
// keeping unattended runs from stalling.
func (h *Hub) Ask(req permissions.AskRequest) (permissions.AskResponse, error) {
	return h.askWindow("", req)
}

// windowAsk 把权限询问限定在单个窗口内：别的窗口既不该看到本窗口会话要执行
// 的命令，也不该替它批准（与 pendingQuestions 的窗口隔离同构）
type windowAsk struct {
	hub      *Hub
	windowID string
}

func (w windowAsk) Ask(req permissions.AskRequest) (permissions.AskResponse, error) {
	return w.hub.askWindow(w.windowID, req)
}

// askWindow 向指定窗口的客户端广播权限询问并等首个应答；windowID 为空表示
// 全部客户端。该窗口无人在线即拒绝，不让无人值守的会话挂到超时
func (h *Hub) askWindow(windowID string, req permissions.AskRequest) (permissions.AskResponse, error) {
	h.mu.Lock()
	n := len(h.clients)
	if windowID != "" {
		n = len(h.windows[windowID])
	}
	h.mu.Unlock()
	if n == 0 {
		return permissions.AskResponse{Deny: true}, errors.New("no web clients connected")
	}

	id := h.nextAskID()
	reply := make(chan permissions.AskResponse, 1)
	h.askMu.Lock()
	h.asks[id] = &pendingAsk{req: req, reply: reply, windowID: windowID}
	h.askMu.Unlock()
	defer func() {
		h.askMu.Lock()
		delete(h.asks, id)
		h.askMu.Unlock()
	}()

	payload, _ := json.Marshal(map[string]any{
		"type":    "permission_ask",
		"id":      id,
		"request": req,
	})
	if windowID == "" {
		h.broadcast(payload)
	} else {
		h.broadcastTo(windowID, payload)
	}

	select {
	case resp := <-reply:
		return resp, nil
	case <-time.After(askTimeout):
		return permissions.AskResponse{}, errors.New("permission prompt timed out")
	}
}

func (h *Hub) nextAskID() string {
	h.askMu.Lock()
	h.serialID++
	id := h.serialID
	h.askMu.Unlock()
	return "ask-" + strconv.FormatInt(id, 10)
}

// handleInbound processes a JSON message from a client. Only
// permission_response is meaningful; anything else is ignored. windowID 是
// 应答者所在窗口，跨窗口应答一律无效
func (h *Hub) handleInbound(windowID string, data []byte) {
	var msg struct {
		Type     string                  `json:"type"`
		ID       string                  `json:"id"`
		Response permissions.AskResponse `json:"response"`
	}
	if err := json.Unmarshal(data, &msg); err != nil {
		return
	}
	if msg.Type != "permission_response" || msg.ID == "" {
		return
	}
	h.answerPermission(msg.ID, windowID, msg.Response)
}

// answerPermission delivers a permission decision to a pending ask — the REST
// path (POST /api/permission/answer) of the WS permission_response frame. It
// reports whether the ask was still pending and belonged to windowID.
func (h *Hub) answerPermission(id, windowID string, resp permissions.AskResponse) bool {
	h.askMu.Lock()
	p := h.asks[id]
	h.askMu.Unlock()
	if p == nil || (p.windowID != "" && p.windowID != windowID) {
		return false
	}
	select {
	case p.reply <- resp:
	default:
	}
	return true
}

// pendingAskFrames 返回该窗口待应答权限询问的重放帧（快照字段用，形状与
// permission_ask 广播帧一致，按发出顺序排列）
func (h *Hub) pendingAskFrames(windowID string) []map[string]any {
	h.askMu.Lock()
	ids := make([]string, 0, len(h.asks))
	for id, p := range h.asks {
		if p.windowID == "" || p.windowID == windowID {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	out := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		out = append(out, map[string]any{"type": "permission_ask", "id": id, "request": h.asks[id].req})
	}
	h.askMu.Unlock()
	return out
}

// serveWS upgrades a request to a WebSocket and runs the client loops until
// disconnect or server shutdown. The caller must have already run requireAuth.
func (h *Hub) serveWS(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		OriginPatterns: []string{"*"}, // token auth already gates access
	})
	if err != nil {
		return
	}
	// We read (permission responses) and write (broadcasts) ourselves, so no
	// CloseRead: its background reader would consume inbound frames and starve
	// the response path below.
	ctx, cancel := context.WithCancel(r.Context())

	windowID := strings.TrimSpace(r.URL.Query().Get("client"))
	if windowID == "" {
		windowID = defaultWindowID
	}

	// Inbound frames are tiny (permission responses); cap them so a stray
	// binary blob cannot balloon memory (the coder/websocket default is a
	// mere 32 KiB, which the protocol doc already promises as 1 MiB).
	conn.SetReadLimit(maxInbound)

	c := &client{
		conn:     conn,
		windowID: windowID,
		send:     make(chan []byte, clientBuffer),
		done:     make(chan struct{}),
	}
	h.addClient(c)

	// Push a full snapshot for this client's window, so the view is current
	// even if a run started while the page was loading or reconnecting.
	if h.snapshotFn != nil {
		if snap, err := h.snapshotFn(windowID); err == nil {
			h.enqueue(c, snap)
		}
	}

	go c.writeLoop(ctx, cancel)

	defer func() {
		h.disconnect(c)
		cancel()
	}()
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		h.handleInbound(windowID, data)
	}
}

// disconnect removes a client and closes its channels and socket (which
// also unblocks a pending Conn.Read during graceful shutdown).
func (h *Hub) disconnect(c *client) {
	h.mu.Lock()
	if _, ok := h.clients[c]; ok {
		delete(h.clients, c)
		c.markClosed()
	}
	n := 0
	if cs := h.windows[c.windowID]; cs != nil {
		delete(cs, c)
		n = len(cs)
		if n == 0 {
			delete(h.windows, c.windowID)
		}
	}
	h.mu.Unlock()
	h.onWindowChange(c.windowID, n)
	c.closeDone.Do(func() { close(c.done) })
	_ = c.conn.Close(websocket.StatusGoingAway, "server shutdown")
}

// writeLoop drains the outbound queue to the socket. Every write and the
// keepalive ping are deadline-bounded: a peer that stops reading (or dies
// without a close frame) must not wedge this goroutine or the read loop —
// on failure the loop exits, cancelling ctx so serveWS's blocked Read
// returns and disconnect() reclaims the connection.
func (c *client) writeLoop(ctx context.Context, cancel context.CancelFunc) {
	defer cancel()
	ticker := time.NewTicker(time.Duration(wsPingInterval.Load()))
	defer ticker.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-ticker.C:
			// 保活 ping 探测半开连接：对端不回 pong（含停止读导致写通道
			// 被 writeFrameMu 卡住）即限时失败，退出并回收连接
			pctx, pcancel := context.WithTimeout(ctx, time.Duration(wsWriteTimeout.Load()))
			err := c.conn.Ping(pctx)
			pcancel()
			if err != nil {
				// 对端无响应：跳过关闭握手立即回收（Close 会被阻塞中的
				// reader 持有的 readMu 卡住 5 秒）
				_ = c.conn.CloseNow()
				return
			}
		case data, ok := <-c.send:
			if !ok {
				_ = c.conn.Close(websocket.StatusGoingAway, "slow client")
				return
			}
			// 单帧限时写：对端停止读时不至永久阻塞（泄漏 goroutine 与连接）
			wctx, wcancel := context.WithTimeout(ctx, time.Duration(wsWriteTimeout.Load()))
			err := c.conn.Write(wctx, websocket.MessageText, data)
			wcancel()
			if err != nil {
				// 对端停止读已证实：跳过关闭握手立即回收
				_ = c.conn.CloseNow()
				return
			}
		}
	}
}

// shutdown closes all client connections (used on graceful server stop).
func (h *Hub) shutdown() {
	h.mu.Lock()
	clients := make([]*client, 0, len(h.clients))
	for c := range h.clients {
		clients = append(clients, c)
	}
	h.mu.Unlock()
	for _, c := range clients {
		h.disconnect(c)
	}
}

type AgentEvent struct {
	Type string `json:"type"`

	// agent_end
	Messages []*ai.Message `json:"messages,omitempty"`
	// turn_end
	ToolResults []*ai.Message `json:"toolResults,omitempty"`

	// message_start / message_update / message_end / turn_end
	Message *ai.Message `json:"message,omitempty"`

	// tool_execution_start / tool_execution_update / tool_execution_end
	ToolCallID    string `json:"toolCallId,omitempty"`
	ToolName      string `json:"toolName,omitempty"`
	Args          any    `json:"args,omitempty"`
	PartialResult any    `json:"partialResult,omitempty"`
	Result        any    `json:"result,omitempty"`
	IsError       bool   `json:"isError,omitempty"`

	// question (mesh remote-task decision request)
	Question *harness.Question `json:"question,omitempty"`
	// notice: host-defined out-of-band payload (generic)
	Notice *harness.Notice `json:"notice,omitempty"`
	// mesh_progress（wire 兼容：kind="mesh_progress" 时提升为顶层字段）
	MeshProgress *mesh.Progress `json:"meshProgress,omitempty"`
}

// AgentEventFrom maps a harness.SessionEvent to its wire representation.
func AgentEventFrom(ev harness.SessionEvent) AgentEvent {
	out := AgentEvent{Type: ev.Type, Question: ev.Question}
	if ev.Notice != nil {
		if p, ok := ev.Notice.Payload.(mesh.Progress); ok && ev.Notice.Kind == "mesh_progress" {
			// 保持既有前端契约：type=mesh_progress + meshProgress 字段
			out.Type = ev.Notice.Kind
			out.MeshProgress = &p
		} else {
			out.Notice = ev.Notice
		}
	}
	switch {
	case ev.Message != nil:
		out.Message = ev.Message
	case ev.Messages != nil:
		out.Messages = ev.Messages
	case ev.ToolResults != nil:
		out.ToolResults = ev.ToolResults
	}
	if ev.ToolCallID != "" {
		out.ToolCallID = ev.ToolCallID
		out.ToolName = ev.ToolName
		out.Args = ev.Args
	}
	if ev.PartialResult != nil {
		out.PartialResult = ev.PartialResult
	}
	if ev.Result != nil {
		out.Result = map[string]any{
			"isError":    ev.IsError,
			"content":    ev.Result.Content,
			"details":    ev.Result.Details,
			"addedTools": ev.Result.AddedToolNames,
		}
		out.IsError = ev.IsError
	}
	return out
}

// marshalAgentEvent converts an event to JSON for broadcast.
func marshalAgentEvent(ev harness.SessionEvent) ([]byte, error) {
	return json.Marshal(AgentEventFrom(ev))
}
