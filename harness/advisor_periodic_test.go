package harness

import (
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Cheivin/agentkit/advisor"
	"github.com/Cheivin/agentkit/loop/agent"
	"github.com/Cheivin/agentkit/loop/ai"
	"github.com/Cheivin/agentkit/models"
	"github.com/Cheivin/agentkit/session"
)

// scriptedAPIStream 为测试模型注册脚本化响应
func scriptedAPIStream(replies ...*ai.Message) ai.APIStreamFunc {
	var mu sync.Mutex
	n := 0
	return func(model *ai.Model, ctx *ai.Context, opts *ai.StreamOptions) *ai.EventStream {
		mu.Lock()
		idx := n
		n++
		mu.Unlock()
		var msg *ai.Message
		if idx < len(replies) {
			msg = replies[idx]
		} else {
			msg = &ai.Message{
				Role:       ai.RoleAssistant,
				StopReason: ai.StopReasonStop,
				Content:    []ai.ContentBlock{ai.TextBlock("NO_CONCERNS")},
				Timestamp:  time.Now().UnixMilli(),
			}
		}
		return ai.LazyStream(func() (*ai.EventStream, error) {
			inner := ai.NewEventStream(4)
			inner.Push(ai.AssistantMessageEvent{Type: ai.EventStart, Partial: msg})
			inner.Push(ai.DoneEvent(msg))
			inner.End(msg)
			return inner, nil
		})
	}
}

// periodicAssistantMsg 构造测试助手文本消息
func periodicAssistantMsg(text string) *ai.Message {
	return &ai.Message{
		Role:       ai.RoleAssistant,
		StopReason: ai.StopReasonStop,
		Content:    []ai.ContentBlock{ai.TextBlock(text)},
		Timestamp:  time.Now().UnixMilli(),
	}
}

// TestPeriodicAdvisorPersistsAsCustomMessage 验证定期模式不挂载工具、终审否决后
// 顾问短评以 EntryCustomMessage 落盘（不伪装用户消息）且重载可回放
func TestPeriodicAdvisorPersistsAsCustomMessage(t *testing.T) {
	dir := t.TempDir()
	manager := session.NewSessionManager(filepath.Join(dir, "sessions"))
	auth := models.LoadAuthStore(filepath.Join(dir, "auth.json"))
	runtime := models.NewModelRuntime(auth)
	runtime.Models.RegisterAPIStream("mock-main", scriptedAPIStream(
		periodicAssistantMsg("first draft"),
		periodicAssistantMsg("revised with proof"),
	))
	runtime.Models.RegisterAPIStream("mock-adv", scriptedAPIStream(
		periodicAssistantMsg("1. Verdict — missing proof\n2. Findings — unmet\n3. Next — add proof"),
		periodicAssistantMsg("NO_CONCERNS"),
	))
	mainModel := &ai.Model{ID: "main", API: "mock-main", Provider: "mock", BaseURL: "http://127.0.0.1", ContextWindow: 100000}
	advModel := &ai.Model{ID: "adv", API: "mock-adv", Provider: "mock", BaseURL: "http://127.0.0.1", ContextWindow: 100000}

	sess, err := NewAgentSession(AgentSessionOptions{
		Cwd:            dir,
		Model:          mainModel,
		SessionManager: manager,
		ModelRuntime:   runtime,
	})
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	if !sess.Agent.GuardrailsEnabled() {
		t.Fatalf("AgentSession must enable loop guardrails by default")
	}

	sess.SetPeriodicAdvisorBuilder(func(s *AgentSession) *advisor.Periodic {
		adv, err := advisor.New(advisor.Options{
			Agent:            s.Agent,
			Model:            advModel,
			Models:           runtime.Models,
			SessionID:        s.CurrentSession().Header.ID,
			SessionIDFunc:    func() string { return s.CurrentSession().Header.ID },
			Material:         EvidenceMaterialFunc(advisor.DefaultMaterial(advModel, advisor.DefaultReserveTokens), func() string { return s.CurrentSession().FilePath }, EvidenceOptions{}),
			DisableInterrupt: true,
		})
		if err != nil {
			t.Fatalf("new advisor: %v", err)
		}
		return advisor.NewPeriodic(adv, advisor.PeriodicOptions{
			OnReview: s.RecordAdvisorReview,
		})
	})

	// 定期模式绝不挂载 advisor() 工具
	for _, tool := range sess.Agent.State().Tools {
		if tool.Name == advisor.ToolName {
			t.Fatalf("periodic mode must not expose advisor tool to the model")
		}
	}

	if err := sess.Prompt("solve it"); err != nil {
		t.Fatalf("prompt: %v", err)
	}

	// 从磁盘重载会话，验证短评是 EntryCustomMessage 而非普通 EntryMessage(user)
	reloaded, err := manager.LoadSession(sess.CurrentSession().FilePath)
	if err != nil {
		t.Fatalf("reload session: %v", err)
	}
	customCount := 0
	for _, e := range reloaded.Entries {
		if e.Type == session.EntryCustomMessage && e.CustomType == advisor.CustomMessageType {
			customCount++
		}
		if e.Type == session.EntryMessage && e.Message != nil && e.Message.Role == ai.RoleUser &&
			strings.Contains(e.Message.Text(), "missing proof") {
			t.Fatalf("advisor review must not be persisted as a regular user EntryMessage")
		}
	}
	if customCount != 1 {
		t.Fatalf("custom_message advisor reviews = %d, want 1", customCount)
	}

	// 重载回放后仍可被 advisor.IsReviewMessage 识别
	msgs := session.ContextEntriesToMessages(reloaded.ContextEntries())
	foundReplay := false
	for _, m := range msgs {
		if advisor.IsReviewMessage(m) && strings.Contains(m.Text(), "missing proof") {
			foundReplay = true
		}
	}
	if !foundReplay {
		t.Fatalf("replayed context entries must preserve advisor review message")
	}
}

// TestPeriodicAdvisorCircuitBreakPersistsUnresolved 终审熔断时把未解决意见落盘
func TestPeriodicAdvisorCircuitBreakPersistsUnresolved(t *testing.T) {
	dir := t.TempDir()
	manager := session.NewSessionManager(filepath.Join(dir, "sessions"))
	auth := models.LoadAuthStore(filepath.Join(dir, "auth.json"))
	runtime := models.NewModelRuntime(auth)
	runtime.Models.RegisterAPIStream("mock-main", scriptedAPIStream(
		periodicAssistantMsg("try 1"),
		periodicAssistantMsg("try 2"),
		periodicAssistantMsg("try 3"),
		periodicAssistantMsg("try 4"),
	))
	runtime.Models.RegisterAPIStream("mock-adv", scriptedAPIStream(
		periodicAssistantMsg("1. Verdict — issue 1"),
		periodicAssistantMsg("1. Verdict — issue 2"),
		periodicAssistantMsg("1. Verdict — issue 3"),
		periodicAssistantMsg("1. Verdict — unresolved final issue"),
	))
	mainModel := &ai.Model{ID: "main", API: "mock-main", Provider: "mock", BaseURL: "http://127.0.0.1", ContextWindow: 100000}
	advModel := &ai.Model{ID: "adv", API: "mock-adv", Provider: "mock", BaseURL: "http://127.0.0.1", ContextWindow: 100000}

	sess, err := NewAgentSession(AgentSessionOptions{
		Cwd:            dir,
		Model:          mainModel,
		SessionManager: manager,
		ModelRuntime:   runtime,
	})
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	sess.SetPeriodicAdvisorBuilder(func(s *AgentSession) *advisor.Periodic {
		adv, err := advisor.New(advisor.Options{
			Agent:            s.Agent,
			Model:            advModel,
			Models:           runtime.Models,
			SessionID:        s.CurrentSession().Header.ID,
			DisableInterrupt: true,
		})
		if err != nil {
			t.Fatalf("new advisor: %v", err)
		}
		return advisor.NewPeriodic(adv, advisor.PeriodicOptions{
			OnReview: s.RecordAdvisorReview,
		})
	})

	if err := sess.Prompt("hard task"); err != nil {
		t.Fatalf("prompt: %v", err)
	}

	reloaded, err := manager.LoadSession(sess.CurrentSession().FilePath)
	if err != nil {
		t.Fatalf("reload session: %v", err)
	}
	foundBroken := false
	for _, e := range reloaded.Entries {
		if e.Type == session.EntryCustomMessage && e.CustomType == advisor.CustomMessageType && e.Display == "circuit_broken" {
			foundBroken = true
		}
	}
	if !foundBroken {
		t.Fatalf("circuit-broken unresolved review must be persisted as custom_message")
	}
}

// TestPeriodicAdvisorForkAndSwitchSession 验证 fork 继承独立定期顾问、切会话重建且边界联动
func TestPeriodicAdvisorForkAndSwitchSession(t *testing.T) {
	dir := t.TempDir()
	manager := session.NewSessionManager(filepath.Join(dir, "sessions"))
	auth := models.LoadAuthStore(filepath.Join(dir, "auth.json"))
	runtime := models.NewModelRuntime(auth)
	runtime.Models.RegisterAPIStream("mock-adv", scriptedAPIStream())
	mainModel := &ai.Model{ID: "main", API: "mock-adv", Provider: "mock", ContextWindow: 100000}
	advModel := &ai.Model{ID: "adv", API: "mock-adv", Provider: "mock", ContextWindow: 100000}

	sess, err := NewAgentSession(AgentSessionOptions{
		Cwd:            dir,
		Model:          mainModel,
		SessionManager: manager,
		ModelRuntime:   runtime,
	})
	if err != nil {
		t.Fatalf("new session: %v", err)
	}

	var boundIDs []string
	sess.SetPeriodicAdvisorBuilder(func(s *AgentSession) *advisor.Periodic {
		boundIDs = append(boundIDs, s.CurrentSession().Header.ID)
		adv, err := advisor.New(advisor.Options{
			Agent:            s.Agent,
			Model:            advModel,
			Models:           runtime.Models,
			SessionID:        s.CurrentSession().Header.ID,
			DisableInterrupt: true,
		})
		if err != nil {
			t.Fatalf("new advisor: %v", err)
		}
		return advisor.NewPeriodic(adv, advisor.PeriodicOptions{})
	})
	firstP := sess.PeriodicAdvisor()
	if firstP == nil {
		t.Fatalf("periodic advisor must be installed on original session")
	}

	// ForkNew 必须重建独立的定期顾问
	fork, err := sess.ForkNew()
	if err != nil {
		t.Fatalf("fork: %v", err)
	}
	if fork.PeriodicAdvisor() == nil || fork.PeriodicAdvisor() == firstP {
		t.Fatalf("fork must receive its own PeriodicAdvisor instance")
	}

	// 制造一次活动并切思考档 → 触发 BoundaryModel 闭合段
	_, _ = firstP.PrepareNextTurn(t.Context(), &agent.TurnContext{
		ToolResults: []*ai.Message{{Role: ai.RoleToolResult, ToolName: "edit"}},
	})
	if err := sess.SetThinkingLevel(agent.ThinkingHigh); err != nil {
		t.Fatalf("set thinking: %v", err)
	}
	if st := firstP.State(); st.TotalLoops != 1 {
		t.Fatalf("SetThinkingLevel must trigger BoundaryModel and close segment, got %+v", st)
	}

	// NewSession 切换会话 → 卸载旧定期顾问并绑定新会话 id
	if err := sess.NewSession(); err != nil {
		t.Fatalf("new session: %v", err)
	}
	if sess.PeriodicAdvisor() == nil || sess.PeriodicAdvisor() == firstP {
		t.Fatalf("NewSession must rebuild periodic advisor for the new session")
	}
	if len(boundIDs) != 3 {
		t.Fatalf("expected 3 builder invocations (orig, fork, newSession), got %d", len(boundIDs))
	}
}
