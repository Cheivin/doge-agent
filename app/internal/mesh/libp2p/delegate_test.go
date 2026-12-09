//go:build mesh

package libp2p

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Cheivin/agentkit/subagent"
	"github.com/Cheivin/doge-agent/app/internal/mesh"
)

// stubDelegateMesh 最小 Mesh 桩：记录 Send 的信封并把伪造结果回灌给 Bridge
type stubDelegateMesh struct {
	mesh.Mesh
	sent   []mesh.Envelope
	bridge *Bridge
	onSend func(env mesh.Envelope)
}

func (s *stubDelegateMesh) Peers() []mesh.PeerInfo {
	return []mesh.PeerInfo{{ID: "peer-1", Profile: mesh.AgentProfile{Accepting: true}}}
}

func (s *stubDelegateMesh) Send(peerID string, env mesh.Envelope) error {
	s.sent = append(s.sent, env)
	if s.onSend != nil {
		go s.onSend(env)
	}
	return nil
}

// replyWith 按 taskID 回一张伪造结果信封（走 Bridge.Handle 的真实路由）
func (s *stubDelegateMesh) replyWith(fn func(taskID string) mesh.ResultPayload) {
	s.onSend = func(env mesh.Envelope) {
		res := fn(env.ID)
		data, _ := json.Marshal(res)
		_ = s.bridge.Handle(mesh.Envelope{Type: mesh.MsgResult, ID: "res-" + env.ID, ReplyTo: env.ID, From: "peer-1", Payload: data})
	}
}

// lastTask 解析最后一次 Send 的任务 payload（Payload 已是 JSON []byte）
func (s *stubDelegateMesh) lastTask() mesh.TaskPayload {
	var tp mesh.TaskPayload
	if len(s.sent) == 0 {
		return tp
	}
	_ = json.Unmarshal(s.sent[len(s.sent)-1].Payload, &tp)
	return tp
}

// stubEmptyMesh 无 peer 的桩：验证"无可用节点即拒绝"不真正派发
type stubEmptyMesh struct {
	mesh.Mesh
}

func (s *stubEmptyMesh) Peers() []mesh.PeerInfo { return nil }

func (s *stubEmptyMesh) Send(peerID string, env mesh.Envelope) error {
	return nil
}

func TestRemoteDelegateImplementsContract(t *testing.T) {
	// 编译级验证：契约实现 + 入参校验 + 无 peer 拒绝（均发生在派发之前）
	b := NewBridge(&stubDelegateMesh{}, nil, time.Second)
	d := NewRemoteDelegate(&stubDelegateMesh{bridge: b}, b, nil, RemoteDelegateOptions{})
	var _ subagent.Delegate = d

	if _, err := d.Run(context.Background(), subagent.Request{Task: ""}); err == nil {
		t.Fatalf("empty task must be rejected")
	}
	if _, err := d.Run(context.Background(), subagent.Request{Task: "x", Context: "weird"}); err == nil {
		t.Fatalf("unknown context must be rejected")
	}
	if _, err := d.Run(context.Background(), subagent.Request{Task: "x", Context: subagent.ContextSummary}); err == nil {
		t.Fatalf("summary without a dispatch session must be rejected")
	}
	dEmpty := NewRemoteDelegate(&stubEmptyMesh{}, b, nil, RemoteDelegateOptions{})
	if _, err := dEmpty.Run(context.Background(), subagent.Request{Task: "x"}); err == nil {
		t.Fatalf("no accepting peer must be rejected")
	}
}

func TestRemoteDelegateRunRoundTrip(t *testing.T) {
	stub := &stubDelegateMesh{bridge: nil}
	b := NewBridge(stub, nil, time.Second)
	stub.bridge = b
	var gotTask mesh.TaskPayload
	stub.replyWith(func(taskID string) mesh.ResultPayload {
		return mesh.ResultPayload{TaskID: taskID, Status: "completed", Output: "remote answer", Session: "remote-sess-7", Truncated: true}
	})

	d := NewRemoteDelegate(stub, b, nil, RemoteDelegateOptions{Peer: "peer-1", Timeout: 5 * time.Second})
	res, err := d.Run(context.Background(), subagent.Request{Task: "list files", Context: subagent.ContextFresh})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.Output != "remote answer" || res.SessionID != "remote-sess-7" || !res.Truncated {
		t.Fatalf("unexpected result %+v", res)
	}
	if gotTask = stub.lastTask(); gotTask.Task != "list files" || gotTask.Context != "fresh" {
		t.Fatalf("unexpected task payload %+v", gotTask)
	}
}

func TestRemoteDelegateMapsFailureAndTimeout(t *testing.T) {
	// 远端报错 → 契约 error
	stub := &stubDelegateMesh{}
	b := NewBridge(stub, nil, time.Second)
	stub.bridge = b
	stub.replyWith(func(taskID string) mesh.ResultPayload {
		return mesh.ResultPayload{TaskID: taskID, Status: "error", Error: "boom"}
	})
	d := NewRemoteDelegate(stub, b, nil, RemoteDelegateOptions{Peer: "peer-1", Timeout: 5 * time.Second})
	if _, err := d.Run(context.Background(), subagent.Request{Task: "x"}); err == nil || err.Error() == "" {
		t.Fatalf("remote error must surface as an error")
	}

	// 无回包 → 超时并发 MsgInterrupt
	stub2 := &stubDelegateMesh{}
	b2 := NewBridge(stub2, nil, time.Second)
	stub2.bridge = b2
	d2 := NewRemoteDelegate(stub2, b2, nil, RemoteDelegateOptions{Peer: "peer-1", Timeout: 80 * time.Millisecond})
	if _, err := d2.Run(context.Background(), subagent.Request{Task: "x"}); err == nil {
		t.Fatalf("timeout must surface as an error")
	}
	foundInterrupt := false
	for _, env := range stub2.sent {
		if env.Type == mesh.MsgInterrupt {
			foundInterrupt = true
		}
	}
	if !foundInterrupt {
		t.Fatalf("timeout must send MsgInterrupt to the remote node")
	}
}
