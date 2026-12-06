package harness

import "github.com/Cheivin/doge-agent/lib/loop/agent"

// 带外会话事件（question / notice）：纯宿主 UI/Mesh 交互协议，不进入 agent
// 循环内核，因此在 harness 定义而非 lib/loop/agent。
const (
	// EventQuestion 由 AgentSession 在外部协作方（远程 mesh 任务）请求决策时
	// 发出。它不属于正常循环事件序：可在任意时刻到达（包括 run 进行中），
	// 应答走 AgentSession.AnswerQuestion 带外通道——绝不经过 agent loop，
	// 否则会卡死阻塞式提问方。
	EventQuestion = "question"

	// EventNotice 携带给 UI 消费端（TUI/Web）的带外通知；与 EventQuestion
	// 一样不进入对话记录，Kind 由宿主自行分类（如 "mesh_progress"）。
	EventNotice = "notice"
)

// Question 是提交给人类消费端（TUI/Web）的决策请求——例如远程 mesh 任务向
// 主控请求指引。UI 展示后经 AgentSession.AnswerQuestion 写回应答，不进入
// 对话流。
type Question struct {
	// ID 路由应答回等待方
	ID string `json:"id"`
	// Prompt 展示给人类的问题文本
	Prompt string `json:"prompt"`
	// Kind 分类问题（远程任务为 "mesh"）
	Kind string `json:"kind,omitempty"`
	// From 来源（远程任务为 mesh PeerID）
	From string `json:"from,omitempty"`
	// Task 该问题所属的远程任务 id
	Task string `json:"task,omitempty"`
}

// Notice 是广播给 UI 消费端、不进入对话记录的带外通知；Kind 分类，
// Payload 由宿主自定义（内核不解释两者）。
type Notice struct {
	Kind    string `json:"kind"`
	Payload any    `json:"payload,omitempty"`
}

// SessionEvent 组合 agent 循环事件与宿主带外事件（Question/Notice），让 UI
// 拿到单一有序事件流：带外事件与 message_update、tool_execution_* 混排到达。
type SessionEvent struct {
	agent.AgentEvent

	// question（EventQuestion 时非 nil）
	Question *Question
	// notice（EventNotice 时非 nil）
	Notice *Notice
}

// SessionListener 接收会话事件流；返回错误中止当前 agent run。
type SessionListener func(ev SessionEvent) error
