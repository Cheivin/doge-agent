//go:build mesh

package libp2p

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Cheivin/agentkit/loop/ai"
	"github.com/Cheivin/agentkit/subagent"
	"github.com/Cheivin/doge-agent/app/internal/mesh"
	"github.com/Cheivin/doge-agent/harness"
)

// RemoteDelegate 把 mesh 远端任务包装成 subagent.Delegate 契约（设计稿 §7.1）：
// remote_agent 工具本体不动（传输、信任、async 语义不变），这里只提供同一
// 契约的另一种实现——与进程内 subagent.Local 可互换。约 90% 的复杂度是传输
// 与信任，契约只收"跑一个子任务"的公共形状。
//
// 契约字段映射：
//   - Request.Context 三模式沿用 mesh 已验证的 fresh|summary|fork 语义（不发明新名字）
//   - Result.SessionID = 远端会话 id，Result.Truncated = 远端截断标志
//   - Request.Ask 的提问通道已由 Bridge 内建（slave 经 contact_supervisor 提问 →
//     SetTaskSession 路由到派发会话），无需经契约传函数
//   - Request.Tools / Depth 由远端节点自己的工具档与策略决定（对端授权是权威
//     闸门），本地不裁剪、不透传
type RemoteDelegate struct {
	m    mesh.Mesh
	b    *Bridge
	sess *harness.AgentSession // 派发会话；nil 仅支持 fresh 模式

	opts RemoteDelegateOptions
}

// RemoteDelegateOptions 远端委托的传输参数
type RemoteDelegateOptions struct {
	Peer    string        // 目标 peer；空则按 Roles 自动选最空闲的 accepting 节点
	Roles   []string      // 能力角色（Peer 为空时用于筛选）
	Timeout time.Duration // 结果等待上限；0 = defaultSyncTimeout
}

// NewRemoteDelegate 构建远端委托实现
func NewRemoteDelegate(m mesh.Mesh, b *Bridge, sess *harness.AgentSession, opts RemoteDelegateOptions) *RemoteDelegate {
	return &RemoteDelegate{m: m, b: b, sess: sess, opts: opts}
}

// Run 实现契约：同步派发一次远端任务并等待结果；ctx 取消/超时向远端发
// MsgInterrupt，远端任务同步停止
func (d *RemoteDelegate) Run(ctx context.Context, req subagent.Request) (*subagent.Result, error) {
	task := strings.TrimSpace(req.Task)
	if task == "" {
		return nil, fmt.Errorf("remote delegate: task is required")
	}
	mode := string(req.Context)
	if mode == "" {
		mode = "fresh"
	}
	if mode != "fresh" && mode != "summary" && mode != "fork" {
		return nil, fmt.Errorf("remote delegate: context must be fresh, summary or fork")
	}
	if d.sess == nil && mode != "fresh" {
		return nil, fmt.Errorf("remote delegate: summary/fork snapshots require a dispatch session")
	}

	peer := d.opts.Peer
	if peer == "" {
		peer = selectPeer(d.m, d.opts.Roles)
		if peer == "" {
			return nil, fmt.Errorf("remote delegate: no connected accepting peer found (run `doge mesh peers` to list nodes)")
		}
	}

	// 结果等待上限：0 取默认；快照走 wire 字段，模型看不见；提问路由到派发
	// 会话（contact_supervisor 对齐）
	timeout := d.opts.Timeout
	if timeout <= 0 {
		timeout = defaultSyncTimeout
	}
	taskID := newID()
	if d.sess != nil {
		d.b.SetTaskSession(taskID, d.sess)
	}
	d.b.SetTaskPeer(taskID, peer)
	snap, err := buildSnapshot(d.sess, mode)
	if err != nil {
		return nil, fmt.Errorf("remote delegate: %v", err)
	}
	payload, _ := json.Marshal(mesh.TaskPayload{
		Task:     task,
		Context:  mode,
		Model:    modelSpec(req.Model),
		Roles:    d.opts.Roles,
		Timeout:  int(timeout.Seconds()),
		Snapshot: snap,
	})

	// 同步路径：预注册 waiter（快速拒绝不丢结果），发送失败即回收
	d.b.armWaiter(taskID, peer)
	if err := d.m.Send(peer, mesh.Envelope{Type: mesh.MsgTask, ID: taskID, To: peer, Payload: payload}); err != nil {
		d.b.forgetTaskSession(taskID)
		return nil, fmt.Errorf("remote delegate: dispatch to %s failed: %v", peer, err)
	}

	res, werr := d.b.WaitForResult(ctx, taskID, timeout)
	if werr == ErrTaskTimeout {
		_ = d.m.Send(peer, mesh.Envelope{Type: mesh.MsgInterrupt, To: peer, ReplyTo: taskID})
		return nil, fmt.Errorf("remote delegate: task %s on %s timed out after %s; interrupt sent", taskID, peer, timeout)
	}
	if werr == ErrTaskAborted {
		_ = d.m.Send(peer, mesh.Envelope{Type: mesh.MsgInterrupt, To: peer, ReplyTo: taskID})
		return nil, fmt.Errorf("remote delegate: task %s aborted: the caller context was canceled; interrupt sent", taskID)
	}
	if d.sess != nil {
		d.b.rememberSession(d.sess.CurrentSession().Header.ID, peer, res.Session)
	}
	switch res.Status {
	case "error":
		return nil, fmt.Errorf("remote delegate: task %s on %s failed: %s", taskID, peer, res.Error)
	case "aborted":
		return nil, fmt.Errorf("remote delegate: task %s on %s was aborted: %s", taskID, peer, res.Error)
	}
	return &subagent.Result{
		Output:    res.Output,
		SessionID: res.Session,
		Truncated: res.Truncated,
	}, nil
}

// modelSpec 渲染模型提示为 provider/id 字符串（远端自行解析）
func modelSpec(m *ai.Model) string {
	if m == nil {
		return ""
	}
	return m.Provider + "/" + m.ID
}

// compile time 断言满足契约
var _ subagent.Delegate = (*RemoteDelegate)(nil)
