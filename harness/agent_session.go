// Package harness agent 会话层：装配 agent/ai/tools/permissions，
// 管理会话、模型目录、配置、技能与提示词模板，是 TUI/Web/print 三种
// 运行模式共用的核心层。
package harness

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Cheivin/agentkit/advisor"
	"github.com/Cheivin/agentkit/compaction"
	"github.com/Cheivin/agentkit/logging"
	"github.com/Cheivin/agentkit/loop/agent"
	"github.com/Cheivin/agentkit/loop/ai"
	"github.com/Cheivin/agentkit/models"
	"github.com/Cheivin/agentkit/permissions"
	"github.com/Cheivin/agentkit/prompts"
	"github.com/Cheivin/agentkit/session"
	"github.com/Cheivin/agentkit/skills"
	"github.com/Cheivin/agentkit/tools"
	"log/slog"
)

// AgentSessionOptions configures an AgentSession.
type AgentSessionOptions struct {
	Cwd           string
	Model         *ai.Model
	ThinkingLevel string
	CustomPrompt  string
	APIKey        string

	SessionManager *session.SessionManager
	Session        *session.Session // existing session to resume, or nil
	ModelRuntime   *models.ModelRuntime

	// Compaction 压缩参数；nil = 默认（启用，reserve 16k / keep-recent 20k）。
	Compaction *compaction.CompactionSettings

	// AttachmentLimits 附件直接注入对话的上限；零值用默认。
	AttachmentLimits AttachmentLimits

	// DisabledSkills 返回当前禁用的技能名集合（宿主按自己的配置实现，可为
	// nil = 不禁用）。每次加载/热重载技能时调用，宿主可在此重读配置文件。
	DisabledSkills func() map[string]bool

	// Logger 是注入的日志出口（nil = 丢弃）。
	Logger *slog.Logger

	Skills          []skills.Skill
	PromptTemplates []prompts.PromptTemplate

	// Paths 配置/数据落点；零值 = 不读全局目录。
	Paths Paths

	// Identity 宿主产品身份（默认提示词与工具环境变量前缀）。
	Identity Identity

	// SkillsDirs 是技能发现目录（--skill 自定义时非默认目录），ReloadConfig
	// 热刷新技能时重扫这里；空则回退 Paths 推导的目录（全局 + 项目）。
	SkillsDirs []string

	// Tools overrides the default built-in tool set.
	Tools []*agent.AgentTool

	// ExtraTools are appended after the default (or overridden) tool set.
	// Used to inject mesh tools (mesh_forward) without re-implementing the
	// default tool construction.
	ExtraTools []*agent.AgentTool

	// PermissionAskHandler resolves "ask" permission decisions (the TUI
	// installs one once running; headless modes leave it nil to deny).
	PermissionAskHandler permissions.AskHandler
}

// AgentSession orchestrates the agent runtime with session persistence,
// compaction, and skills. It is the shared core of print/json/interactive
// modes (following the AgentSession).
type AgentSession struct {
	Cwd     string
	Agent   *agent.Agent
	Session *session.Session

	ModelRuntime   *models.ModelRuntime
	SessionManager *session.SessionManager

	skills           []skills.Skill
	skillsDirs       []string
	promptTemplates  []prompts.PromptTemplate
	compaction       compaction.CompactionSettings
	attachmentLimits AttachmentLimits
	disabledSkillsFn func() map[string]bool
	logger           *slog.Logger
	paths            Paths
	identity         Identity
	customPrompt     string
	apiKey           string
	// Tool configuration inherited by forked sessions (ForkNew/ForkSession):
	// customTools is the Tools override, extraTools the injected extras (mesh
	// tools). Without this, a web window that forks its own session would lose
	// mesh_forward and only get the default tool set.
	customTools []*agent.AgentTool
	extraTools  []*agent.AgentTool
	// extraToolsBuilders builds PER-SESSION injected tools (e.g. the mesh
	// remote_agent tool, the advisor tool) bound to the session being
	// constructed. Each capability registers its own factory via
	// AddSessionToolsBuilder; every fork inherits them all and builds its own
	// instance bound to itself, so async results route back to the session
	// that dispatched instead of the shared one.
	extraToolsBuilders []func(*AgentSession) []*agent.AgentTool
	// periodicAdvisorBuilder 构建会话级定期审阅控制器（不挂载 advisor() 工具）；
	// fork 各自重建，切换会话时卸载旧实例并重绑新会话。
	periodicAdvisorBuilder func(*AgentSession) *advisor.Periodic
	periodicAdvisor        *advisor.Periodic
	periodicDetach         func()
	// advisorStatsFn 按需顾问的用量统计源（nil = 未启用）；app 装配时注入，
	// fork 的工具工厂各自重建时同样注入各自实例
	advisorStatsFn func() advisor.Stats
	// toolGroups 可整体挂载/卸载的工具组（如 mcp 代理 + direct 提升），
	// 启动时注入一次。会话级启停记录 desired，由 ReloadConfig 落地。
	toolGroups map[string]*toolGroup
	// cwdCell binds the tool operations to this session's working directory
	// (never the process cwd), so several agents can work side by side in
	// different directories.
	cwdCell *tools.CwdCell

	mu                        sync.Mutex
	compactInProgress         bool
	overflowRecoveryAttempted bool
	// goal 是本次运行的用户原始诉求，remindGoal 标记压缩后必须复述一次。
	// 两者由 beforeRequest 在 agent loop 协程读，故写持锁。
	goal       string
	remindGoal bool

	// ops is the per-session tool operations carrying session identity and
	// the code-tool caller. Swapping sessions updates these fields in place
	// (like cwdCell.Set), so concurrent sessions never share them.
	ops *tools.Operations

	// consumers are external event subscribers (TUI/Web/mesh). kind marks
	// whether a human interacts on the other end; see InteractiveCount.
	consumers []*consumerEntry

	// pendingQuestions maps question IDs to the answer channel a caller
	// (mesh bridge) is blocking on. Answers arrive out-of-band from a UI via
	// AnswerQuestion, bypassing the agent loop.
	pendingQuestions map[string]chan string

	// permissions is the tool-call permission decider (nil when disabled).
	permissions *permissions.Decider
}

// ConsumerKind classifies an event consumer: does a human sit on the other
// end, or is it an unattended headless listener (web hub with no browser,
// mesh forwarder, recorder)? Question routing and availability checks use
// InteractiveCount, which only counts ConsumerInteractive.
type ConsumerKind int

const (
	// ConsumerHeadless is an unattended listener (no human present).
	ConsumerHeadless ConsumerKind = iota
	// ConsumerInteractive has a human available to answer prompts.
	ConsumerInteractive
)

// summarizeTimeout 压缩摘要请求的上限：超时即放弃本次压缩，避免卡住后
// compactInProgress 永久为真、该会话压缩功能从此失效
const summarizeTimeout = 2 * time.Minute

const (
	// reminderEveryNTurns 目标复述的间隔：够密能纠偏，够疏不占预算
	reminderEveryNTurns = 6
	// goalMaxBytes 复述的长度上限：首条消息可能是整篇文档，超出部分不复述
	goalMaxBytes = 2000
)

// consumerEntry pairs a subscribed listener with its interactivity kind.
type consumerEntry struct {
	fn   SessionListener
	kind ConsumerKind
}

// NewAgentSession builds a session: tools, agent, system prompt, session
// storage.
func NewAgentSession(opts AgentSessionOptions) (*AgentSession, error) {
	// 宿主禁用的技能加载前剔除，模型不可见也不可调用
	loaded := skills.FilterDisabled(opts.Skills, callDisabledSkills(opts.DisabledSkills))
	s := &AgentSession{
		Cwd:              opts.Cwd,
		ModelRuntime:     opts.ModelRuntime,
		SessionManager:   opts.SessionManager,
		skills:           loaded,
		skillsDirs:       opts.SkillsDirs,
		promptTemplates:  opts.PromptTemplates,
		customPrompt:     opts.CustomPrompt,
		apiKey:           opts.APIKey,
		customTools:      opts.Tools,
		extraTools:       opts.ExtraTools,
		attachmentLimits: opts.AttachmentLimits,
		disabledSkillsFn: opts.DisabledSkills,
		logger:           logging.OrDiscard(opts.Logger),
		paths:            opts.Paths,
		identity:         opts.Identity,
		cwdCell:          tools.NewCwdCell(opts.Cwd),
	}
	if opts.Compaction != nil {
		s.compaction = *opts.Compaction
	} else {
		s.compaction = compaction.DefaultCompactionSettings()
	}

	// Code tool bridge and session identity are per-session: they ride on the
	// session's Operations below, never on package globals.

	if opts.Session != nil {
		s.Session = opts.Session
	} else {
		sess, err := opts.SessionManager.CreateSession(opts.Cwd)
		if err != nil {
			return nil, err
		}
		s.Session = sess
	}

	// Built-in tools, bound to the session's working directory via the cwd
	// cell (relative paths and commands resolve there, not in the process
	// cwd). Session identity and the code-tool caller are stamped onto the
	// per-session Operations, so parallel sessions never share them.
	toolSet := opts.Tools
	if toolSet == nil {
		ops := tools.WithCwd(tools.LocalOperations(), s.cwdCell)
		ops.EnvPrefix = s.identity.EnvPrefix
		ops.SessionID = s.Session.Header.ID
		ops.SessionFile = s.Session.FilePath
		ops.CodeCaller = s.codeToolCaller
		s.ops = ops
		toolSet = tools.AllTools(ops)
	}
	toolSet = append(toolSet, opts.ExtraTools...)
	if len(s.skills) > 0 {
		toolSet = append(toolSet, skills.Tool(s.skills))
	}

	// Restore messages from the session context (compaction-aware).
	contextEntries := s.Session.ContextEntries()
	messages := session.ContextEntriesToMessages(contextEntries)

	// Permission policy: global + project files; built-in high-risk
	// command denial applies even without a config file.
	if policy, err := permissions.LoadPolicy(permissions.DefaultPaths(opts.Paths.AgentDir, opts.Paths.projectDir(opts.Cwd))...); err != nil {
		return nil, err
	} else {
		decider := permissions.NewDecider(policy, opts.Cwd, opts.PermissionAskHandler)
		if policy.LLMApproval.Enabled {
			decider.SetApprover(&LLMApprover{
				Runtime:   opts.ModelRuntime,
				Model:     opts.Model,
				ModelSpec: policy.LLMApproval.Model,
			})
		}
		s.permissions = decider
	}

	agentOpts := agent.AgentOptions{
		BeforeToolCall:  s.checkToolPermission,
		PrepareNextTurn: s.prepareNextTurn,
		BeforeRequest:   s.beforeRequest,
		Guardrails:      &agent.GuardrailsOptions{},
		SystemPrompt:    buildSystemPromptWithTools(opts.CustomPrompt, toolSet, opts.Cwd, loaded, opts.Paths, opts.Identity),
		Model:           opts.Model,
		ThinkingLevel:   opts.ThinkingLevel,
		Tools:           toolSet,
		Messages:        messages,
		StreamFn: func(model *ai.Model, ctx *ai.Context, options *ai.StreamOptions) *ai.EventStream {
			if opts.APIKey != "" {
				options.APIKey = opts.APIKey
			}
			return opts.ModelRuntime.Models.Stream(model, ctx, options)
		},
		SessionID: s.Session.Header.ID,
	}
	s.Agent = agent.NewAgent(agentOpts)
	s.Agent.Subscribe(s.handleAgentEvent)
	return s, nil
}

// checkToolPermission is the beforeToolCall hook: it blocks tool calls
// that the permission policy denies, with a visible reason.
func (s *AgentSession) checkToolPermission(ctx agent.BeforeToolCallContext) (*agent.BeforeToolCallResult, error) {
	if s.permissions == nil {
		return nil, nil
	}
	return s.permissions.BeforeToolCall(ctx)
}

// codeToolCaller implements tools.CodeCaller: every tool call made from
// inside a code script is checked against the permission policy, then run
// through the session's real tool implementation.
func (s *AgentSession) codeToolCaller(name string, args map[string]any) (string, bool, error) {
	if s.permissions != nil {
		allowed, reason := s.permissions.Check(permissions.CheckContext{
			ToolName: name,
			Args:     args,
			Cwd:      s.Cwd,
		})
		if !allowed {
			return "Permission denied: " + reason, true, nil
		}
	}
	if s.Agent == nil {
		return "agent not initialized", true, nil
	}
	var tool *agent.AgentTool
	for _, t := range s.Agent.State().Tools {
		if t.Name == name {
			tool = t
			break
		}
	}
	if tool == nil {
		return "tool not found: " + name, true, nil
	}
	result, err := tool.Execute("code-call", args, context.Background(), nil)
	if err != nil {
		return "tool failed: " + err.Error(), true, nil
	}
	if result == nil {
		return "tool returned no result", true, nil
	}
	var sb strings.Builder
	for _, b := range result.Content {
		if b.Type == ai.ContentTypeText {
			sb.WriteString(b.Text)
		}
	}
	return sb.String(), false, nil
}

// SetPermissionAskHandler installs the ask handler (e.g. once the TUI
// program is running). Headless decisions stay denied without it.
//
// Remote-task and automation forks refuse ask handlers: they run unattended,
// and their permission contract is the dispatch level (readonly/write/full)
// plus permission.json. An observer that opens the fork (e.g. the slave's web
// console viewing a running remote task) must not turn asks into a block on
// its prompt modal — that stalls the whole remote run for the ask timeout.
func (s *AgentSession) SetPermissionAskHandler(h permissions.AskHandler) {
	if s.Session != nil && (s.Session.Header.Kind == SessionKindRemote || s.Session.Header.Kind == SessionKindAutomation) {
		return
	}
	if s.permissions != nil {
		s.permissions.SetAskHandler(h)
	}
}

// log 返回日志出口（直接构造的会话未注入时丢弃）
func (s *AgentSession) log() *slog.Logger {
	return logging.OrDiscard(s.logger)
}

// callDisabledSkills 安全调用宿主的禁用技能回调
func callDisabledSkills(fn func() map[string]bool) map[string]bool {
	if fn == nil {
		return nil
	}
	return fn()
}

// disabledSkills 返回当前禁用技能集合（热重载时重问宿主）
func (s *AgentSession) disabledSkills() map[string]bool {
	return callDisabledSkills(s.disabledSkillsFn)
}

// buildSystemPromptWithTools assembles the prompt without needing the agent.
// 全局（~/.doge/agent/AGENTS.md）与项目（cwd 的 AGENTS.md/CLAUDE.md）上下文
// 都在组装时现读，重载提示词即重读文件。
func buildSystemPromptWithTools(customPrompt string, toolSet []*agent.AgentTool, cwd string, skills []skills.Skill, paths Paths, identity Identity) string {
	return prompts.BuildSystemPrompt(prompts.SystemPromptOptions{
		CustomPrompt:   customPrompt,
		Tools:          toolSet,
		Product:        identity.Name,
		GlobalContext:  prompts.LoadGlobalContext(paths.globalContextFile()),
		ProjectContext: prompts.LoadProjectContext(cwd),
		SkillsBlock:    formatSkillsBlock(skills),
		Cwd:            cwd,
		CodeDiscipline: true, // doge 是编码宿主，默认模板带代码纪律段
	})
}

// formatSkillsBlock 把技能渲染成提示词块（空集返回空串）
func formatSkillsBlock(loaded []skills.Skill) string {
	if len(loaded) == 0 {
		return ""
	}
	return skills.FormatSkillsForPrompt(loaded)
}

// buildSystemPrompt rebuilds the prompt with the current tool set (used
// after tool changes).
func (s *AgentSession) buildSystemPrompt(customPrompt string) string {
	state := s.Agent.State()
	return buildSystemPromptWithTools(customPrompt, state.Tools, s.Cwd, s.loadedSkills(), s.paths, s.identity)
}

// loadedSkills 返回当前技能集快照（reloadSkills 可从 HTTP goroutine 写入，
// 读方一律走这里）
func (s *AgentSession) loadedSkills() []skills.Skill {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.skills
}

// AppendExtraTools attaches additional tools to the session's extra tool set
// and the live agent, and rebuilds the system prompt so the new tools are
// announced. Forks (ForkNew/ForkSession/ForkRemote) inherit them through the
// extraTools field — this is how the mesh mesh_forward/mesh_peers/status tools,
// which are session-agnostic, reach current and forked sessions.
func (s *AgentSession) AppendExtraTools(tools []*agent.AgentTool) {
	if len(tools) == 0 {
		return
	}
	s.mu.Lock()
	s.extraTools = append(s.extraTools, tools...)
	s.mu.Unlock()
	s.addSessionTools(tools)
}

// addSessionTools adds tools to the live agent and system prompt WITHOUT
// putting them in extraTools (so forks never inherit a shared instance — a
// per-session tool like remote_agent must be rebuilt per fork). The lock must
// not be held by the caller.
func (s *AgentSession) addSessionTools(tools []*agent.AgentTool) {
	if len(tools) == 0 {
		return
	}
	s.Agent.SetTools(append(s.Agent.State().Tools, tools...))
	s.Agent.SetSystemPrompt(s.buildSystemPrompt(s.customPrompt))
}

// SetExtraToolsBuilder 追加一个会话级工具工厂（等价于 AddSessionToolsBuilder）。
// 保留这个名字是为了兼容既有调用方；它**不再清空**已注册的工厂——多个可选能力
// （mesh、advisor）必须共存，后注册的不能顶掉先注册的，否则 fork 会静默丢工具。
func (s *AgentSession) SetExtraToolsBuilder(fn func(*AgentSession) []*agent.AgentTool) {
	s.AddSessionToolsBuilder(fn)
}

// AddSessionToolsBuilder 追加一个会话级工具工厂并立即应用到本会话；fork 会各自
// 重建。工厂产出的工具进 live agent 与系统提示词，但不进 extraTools——绑定会话
// 自身的工具（remote_agent、advisor）必须每个 fork 各建一份。
func (s *AgentSession) AddSessionToolsBuilder(fn func(*AgentSession) []*agent.AgentTool) {
	if fn == nil {
		return
	}
	s.mu.Lock()
	s.extraToolsBuilders = append(s.extraToolsBuilders, fn)
	s.mu.Unlock()
	s.addSessionTools(fn(s))
}

// SetPeriodicAdvisorBuilder 注册会话级定期审阅控制器工厂并立即安装到本会话。
// 定期模式不挂载 advisor() 工具；fork 各自重建，切换会话（/new、/open）时
// 卸载旧控制器并绑定到新会话。
func (s *AgentSession) SetPeriodicAdvisorBuilder(fn func(*AgentSession) *advisor.Periodic) {
	s.mu.Lock()
	s.periodicAdvisorBuilder = fn
	s.mu.Unlock()
	s.installPeriodicAdvisor()
}

// PeriodicAdvisor 返回当前会话绑定的定期审阅控制器（未启用返回 nil）
func (s *AgentSession) PeriodicAdvisor() *advisor.Periodic {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.periodicAdvisor
}

// SetAdvisorStats 注入按需顾问的用量统计源（UI 用量面板读这里）
func (s *AgentSession) SetAdvisorStats(fn func() advisor.Stats) {
	s.mu.Lock()
	s.advisorStatsFn = fn
	s.mu.Unlock()
}

// AdvisorStats 返回按需顾问的用量统计；第二返回值 false = 本会话未启用按需顾问
func (s *AgentSession) AdvisorStats() (advisor.Stats, bool) {
	s.mu.Lock()
	fn := s.advisorStatsFn
	s.mu.Unlock()
	if fn == nil {
		return advisor.Stats{}, false
	}
	return fn(), true
}

// AdvisorUsage 返回本会话顾问的独立用量（定期模式经 PeriodicAdvisor 取，
// 按需模式走注入的统计源）；false = 未启用任何形态的顾问
func (s *AgentSession) AdvisorUsage() (advisor.Stats, bool) {
	if p := s.PeriodicAdvisor(); p != nil {
		return p.Advisor().Stats(), true
	}
	return s.AdvisorStats()
}

// AdvisorEnabled 报告本会话是否启用了任何形态的顾问（定期或按需）
func (s *AgentSession) AdvisorEnabled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.periodicAdvisor != nil || s.advisorStatsFn != nil
}

// installPeriodicAdvisor 卸载旧定期顾问并按当前会话重建安装
func (s *AgentSession) installPeriodicAdvisor() {
	s.mu.Lock()
	oldDetach := s.periodicDetach
	builder := s.periodicAdvisorBuilder
	s.periodicDetach = nil
	s.periodicAdvisor = nil
	s.mu.Unlock()

	if oldDetach != nil {
		oldDetach()
	}
	if builder == nil {
		return
	}
	p := builder(s)
	if p == nil {
		return
	}
	detach := p.Install()
	s.mu.Lock()
	s.periodicAdvisor = p
	s.periodicDetach = detach
	s.mu.Unlock()
}

// RecordAdvisorReview 处理定期顾问的审阅回调：触及熔断的未解决意见不会经
// pending 注入主循环，必须在此直接落盘为 EntryCustomMessage 留存，可回放。
func (s *AgentSession) RecordAdvisorReview(r *advisor.Review) {
	if r == nil || !r.CircuitBroken {
		return
	}
	entry := &session.SessionEntry{
		Type:       session.EntryCustomMessage,
		CustomType: advisor.CustomMessageType,
		Display:    "circuit_broken",
		Content:    []ai.ContentBlock{ai.TextBlock(r.Text)},
		Data:       r,
		Timestamp:  time.Now().UnixMilli(),
	}
	if err := s.CurrentSession().AppendCustomEntry(entry); err != nil {
		s.log().Warn("advisor circuit-broken review persist failed",
			"session", s.CurrentSession().Header.ID, "err", err)
	}
}

// handleAgentEvent persists messages and triggers compaction checks.
func (s *AgentSession) handleAgentEvent(ev agent.AgentEvent) error {
	var persistErr error
	switch ev.Type {
	case agent.EventMessageEnd:
		msg := ev.Message
		if msg == nil {
			return nil
		}
		switch msg.Role {
		case ai.RoleUser:
			// 顾问短评不伪装成普通用户消息：以 EntryCustomMessage 落盘，重载可回放
			if advisor.IsReviewMessage(msg) {
				persistErr = s.CurrentSession().AppendCustomEntry(&session.SessionEntry{
					Type:       session.EntryCustomMessage,
					CustomType: advisor.CustomMessageType,
					Content:    msg.Blocks(),
					Data:       msg.Details,
					Timestamp:  msg.Timestamp,
				})
			} else {
				persistErr = s.CurrentSession().AppendMessage(msg)
			}
		case ai.RoleAssistant, ai.RoleToolResult:
			persistErr = s.CurrentSession().AppendMessage(msg)
		}
		if persistErr != nil {
			// A failed append aborts the run (the error propagates
			// through the emit chain); log it — this is the one failure
			// that otherwise ends a run silently.
			s.log().Error("session persist failed (run will stop)",
				"session", s.CurrentSession().Header.ID, "role", msg.Role, "err", persistErr)
		}
	case agent.EventAgentEnd:
		// Compaction check after the run finishes.
		s.checkCompaction()
	}
	// The event is always broadcast to consumers: a persistence failure must
	// not hide the event from observers (TUI/Web/mesh). The error still
	// propagates so the run aborts — an unwritable session cannot continue.
	s.fanOut(SessionEvent{AgentEvent: ev})
	return persistErr
}

// fanOut delivers an event to every registered consumer. Consumers are
// snapshotted under lock but invoked without it, so a slow consumer never
// stalls subscription bookkeeping. A consumer error is observational only:
// it is debug-logged and never allowed to abort the run.
func (s *AgentSession) fanOut(ev SessionEvent) {
	s.mu.Lock()
	consumers := make([]*consumerEntry, len(s.consumers))
	copy(consumers, s.consumers)
	s.mu.Unlock()
	for _, c := range consumers {
		if err := c.fn(ev); err != nil {
			s.log().Debug("agent session consumer error", "err", err)
		}
	}
}

// Prompt sends a user message, expanding skills and prompt templates, and
// checks compaction before sending. When the agent is mid-run (streaming), the
// message is queued as a steering message instead of being rejected, so it
// interrupts the current tool batch and is injected into the next turn.
func (s *AgentSession) Prompt(text string) error {
	if s.Agent.State().IsStreaming {
		s.Agent.Steer(ai.NewUserTextMessage(s.expandCommands(text)))
		return nil
	}
	// 先记目标再压缩：压缩后的强制复述要指向当前这次，而不是上一轮
	s.setGoal(text)
	// Check compaction before sending.
	s.checkCompaction()
	return s.Agent.Prompt(s.expandCommands(text))
}

// setGoal 记下本次运行的用户原始诉求（展开前，技能正文可能很长）
func (s *AgentSession) setGoal(text string) {
	s.mu.Lock()
	s.goal = truncateGoal(text)
	s.mu.Unlock()
}

// truncateGoal 按 rune 边界截断，避免把多字节字符切成半个
func truncateGoal(text string) string {
	if len(text) <= goalMaxBytes {
		return text
	}
	cut := goalMaxBytes
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + "…"
}

// beforeRequest 在每次采样请求前注入提醒：长跑时复述原始诉求防止跑偏，
// 压缩后强制复述一次（摘要会冲掉目标）。提醒只进本次请求，不落盘。
func (s *AgentSession) beforeRequest(ctx *agent.AgentContext, turn int) []*ai.Message {
	s.mu.Lock()
	goal, forced := s.goal, s.remindGoal
	s.remindGoal = false
	s.mu.Unlock()
	// turn 从 0 起，首个请求的目标就是最新消息，复述纯浪费
	if goal == "" || (!forced && (turn+1)%reminderEveryNTurns != 0) {
		return nil
	}
	return []*ai.Message{ai.NewUserTextMessage(
		"<system-reminder>\nThe user's original request for this task:\n\n" + goal +
			"\n\nStay on this request. If it is already satisfied, say so instead of starting unrelated work.\n</system-reminder>",
	)}
}

// expandCommands expands /skill:name and prompt template invocations.
func (s *AgentSession) expandCommands(text string) string {
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "/skill:") {
		return skills.ExpandSkillCommand(s.loadedSkills(), trimmed)
	}
	if strings.HasPrefix(trimmed, "/") && !strings.HasPrefix(trimmed, "//") {
		name := trimmed[1:]
		if idx := strings.IndexAny(name, " \t"); idx >= 0 {
			name = name[:idx]
		}
		for _, t := range s.promptTemplates {
			if t.Name == name {
				args := ""
				if idx := strings.IndexAny(trimmed, " \t"); idx >= 0 {
					args = trimmed[idx+1:]
				}
				return prompts.ExpandPromptTemplate(t, args)
			}
		}
	}
	return text
}

// AgentRuntime returns the underlying agent runtime.
func (s *AgentSession) AgentRuntime() *agent.Agent {
	return s.Agent
}

// prepareNextTurn is the per-turn hook. When the assistant emits a
// <skill name location/> block (the model-invocation syntax), the skill's
// content is loaded and delivered as a follow-up user message, so the next
// turn can act on it. Blocks resolve only against the session's loaded
// skills — never against arbitrary paths the model might write into the
// block. The other invocation paths (the "skill" tool, and /skill: inline
// content) do not produce blocks, so they never land here.
func (s *AgentSession) prepareNextTurn(_ context.Context, c *agent.TurnContext) (*agent.TurnUpdate, error) {
	loadedSkills := s.loadedSkills()
	if len(loadedSkills) == 0 || c.Message == nil {
		return nil, nil
	}
	var loaded []string
	for _, b := range c.Message.Content {
		if b.Type != ai.ContentTypeText {
			continue
		}
		loaded = append(loaded, skills.ResolveSkillBlocks(b.Text, loadedSkills)...)
	}
	for _, c := range loaded {
		s.Agent.FollowUp(ai.NewUserTextMessage(c))
	}
	return nil, nil
}

// Subscribe registers an event consumer (TUI, web console, mesh forwarder).
// kind marks whether a human interacts on the other end; a web hub that has
// no browser connected may downgrade itself to ConsumerHeadless via setKind.
// The returned unsubscribe is idempotent and removes by identity.
func (s *AgentSession) Subscribe(l SessionListener, kind ConsumerKind) (unsubscribe func(), setKind func(ConsumerKind)) {
	s.mu.Lock()
	entry := &consumerEntry{fn: l, kind: kind}
	s.consumers = append(s.consumers, entry)
	s.mu.Unlock()

	var once sync.Once
	unsubscribe = func() {
		once.Do(func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			for i, e := range s.consumers {
				if e == entry {
					s.consumers = append(s.consumers[:i], s.consumers[i+1:]...)
					return
				}
			}
		})
	}
	setKind = func(k ConsumerKind) {
		s.mu.Lock()
		entry.kind = k
		s.mu.Unlock()
	}
	return unsubscribe, setKind
}

// ConsumerCount returns the number of registered event consumers.
func (s *AgentSession) ConsumerCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.consumers)
}

// InteractiveCount returns how many consumers have a human on the other end.
// Question routing (mesh) and availability checks use this, not ConsumerCount:
// a headless listener (web hub with no browser) must not count as "someone
// will answer".
func (s *AgentSession) InteractiveCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.consumers {
		if c.kind == ConsumerInteractive {
			n++
		}
	}
	return n
}

// AskQuestion surfaces a decision request to the human consumers (TUI/Web)
// via the session pub-sub and returns a channel that receives the answer.
// The answer bypasses the agent loop entirely (see AnswerQuestion), so a
// blocking questioner never deadlocks a running agent. It returns an error
// when no interactive consumer is present — callers fall back to their own
// resolution (e.g. an unattended LLM self-answer).
func (s *AgentSession) AskQuestion(q Question) (<-chan string, error) {
	if q.ID == "" {
		q.ID = newQuestionID()
	}
	if s.InteractiveCount() == 0 {
		return nil, errors.New("no interactive consumer to answer the question")
	}
	reply := make(chan string, 1)
	s.mu.Lock()
	if s.pendingQuestions == nil {
		s.pendingQuestions = map[string]chan string{}
	}
	s.pendingQuestions[q.ID] = reply
	s.mu.Unlock()
	s.emitQuestion(q)
	return reply, nil
}

// AnswerQuestion writes a human's answer to a pending question without
// touching the conversation transcript or the agent loop. It reports whether
// the question id was pending.
func (s *AgentSession) AnswerQuestion(id, text string) bool {
	s.mu.Lock()
	reply := s.pendingQuestions[id]
	if reply != nil {
		delete(s.pendingQuestions, id)
	}
	s.mu.Unlock()
	if reply == nil {
		return false
	}
	select {
	case reply <- text:
	default:
	}
	return true
}

// emitQuestion fans a question event out to the session consumers.
func (s *AgentSession) emitQuestion(q Question) {
	s.fanOut(SessionEvent{AgentEvent: agent.AgentEvent{Type: EventQuestion}, Question: &q})
}

// Notify broadcasts an out-of-band notification (host-defined kind/payload) to
// the session's UI consumers without entering the conversation transcript.
func (s *AgentSession) Notify(kind string, payload any) {
	s.fanOut(SessionEvent{AgentEvent: agent.AgentEvent{Type: EventNotice}, Notice: &Notice{Kind: kind, Payload: payload}})
}

// newQuestionID 返回短随机 id（问题路由用）
func newQuestionID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// SwitchModel resolves and switches the active model (slash /model command).
func (s *AgentSession) SwitchModel(spec string) error {
	model, thinking, err := s.ModelRuntime.ResolveModel(spec)
	if err != nil {
		return err
	}
	s.Agent.SetModel(model)
	if thinking != "" {
		s.Agent.SetThinkingLevel(thinking)
	}
	if p := s.PeriodicAdvisor(); p != nil {
		p.OnBoundary(advisor.BoundaryModel)
	}
	return nil
}

// SetThinkingLevel 调整推理级别并落 thinking_level_change entry（TUI /model、Web /api/thinking 共用）
func (s *AgentSession) SetThinkingLevel(level string) error {
	s.Agent.SetThinkingLevel(level)
	if p := s.PeriodicAdvisor(); p != nil {
		p.OnBoundary(advisor.BoundaryModel)
	}
	return s.CurrentSession().AppendCustomEntry(&session.SessionEntry{
		Type:          session.EntryThinkingLevelChange,
		ThinkingLevel: level,
	})
}

// ModelSummary 模型选择器条目（Web 端 ModelInfo 的终端子集）
type ModelSummary struct {
	Spec      string // provider/id 模型规格
	Name      string // 展示名
	Available bool   // 密钥或免密端点可用
}

// ListModels 可用模型列表（当前模型兜底追加），按 spec 排序；TUI /model 选择器与 Web /api/models 同口径
func (s *AgentSession) ListModels() []ModelSummary {
	seen := map[string]bool{}
	var out []ModelSummary
	for _, m := range s.ModelRuntime.Models.AvailableModels() {
		spec := m.Provider + "/" + m.ID
		seen[spec] = true
		out = append(out, ModelSummary{Spec: spec, Name: m.Name, Available: true})
	}
	if cur := s.Agent.State().Model; cur != nil {
		spec := cur.Provider + "/" + cur.ID
		if !seen[spec] {
			// 当前模型已不可用（如密钥被移除）时兜底追加，选择器不丢当前项
			out = append(out, ModelSummary{Spec: spec, Name: cur.Name, Available: false})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Spec < out[j].Spec })
	return out
}

// thinkingLevelOrder 规范档位顺序；未收录档位按字母序排在末尾
var thinkingLevelOrder = map[string]int{"minimal": 0, "low": 1, "medium": 2, "high": 3, "xhigh": 4}

// DeclaredThinkingLevels 模型声明的思考档位（ThinkingLevelMap key，含 off），未声明返回 nil；
// Web /api/models 与 TUI /thinking 选择器共用同一口径
func DeclaredThinkingLevels(m *ai.Model) []string {
	if len(m.ThinkingLevelMap) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m.ThinkingLevelMap))
	for k := range m.ThinkingLevelMap {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		oi, oj := thinkingLevelOrder[keys[i]], thinkingLevelOrder[keys[j]]
		if oi != oj {
			return oi < oj
		}
		return keys[i] < keys[j]
	})
	return keys
}

// ReloadConfig re-reads auth.json, models.json and permission.json from disk
// so edits take effect without a restart. Credentials load first so the
// rebuilt catalog can resolve keys; the current model is re-pointed at its
// fresh catalog entry so new requests bill at the updated prices (its
// identity is unchanged).
func (s *AgentSession) ReloadConfig() error {
	if s.ModelRuntime != nil && s.ModelRuntime.Auth != nil {
		if err := s.ModelRuntime.Auth.Reload(); err != nil {
			return err
		}
	}
	if s.ModelRuntime != nil {
		if err := s.ModelRuntime.Reload(s.paths.modelsFile()); err != nil {
			return err
		}
		s.refreshCurrentModel()
	}
	// 会话级 MCP 启停在这里落地（用户手动重载才生效）
	s.applyToolGroups()
	// 技能目录热刷新（skills-zip apply / 手动装技能后生效入口）
	s.reloadSkills()
	// 上下文文件（全局/项目 AGENTS.md）热重读：改完 /reload 即生效
	s.Agent.SetSystemPrompt(s.buildSystemPrompt(s.customPrompt))
	return s.reloadPermissions()
}

// reloadSkills 重扫技能目录：技能集变化时替换 skill 工具并重建系统提示，
// 让新装技能无需新建会话即生效。进行中的 run 不受影响（工具清单下一轮生效）。
func (s *AgentSession) reloadSkills() {
	dirs := s.skillsDirs
	if len(dirs) == 0 {
		dirs = s.paths.skillsDirs(s.Cwd)
	}
	fresh := skills.LoadSkills(dirs...)
	fresh = skills.FilterDisabled(fresh, s.disabledSkills())
	// skills 与 agent loop（prepareNextTurn/expandCommands）并发读，写必须持锁
	s.mu.Lock()
	unchanged := slices.Equal(s.skills, fresh)
	if !unchanged {
		s.skills = fresh
	}
	s.mu.Unlock()
	if unchanged {
		return
	}
	// 重建工具清单：摘掉旧 skill 工具，按需补上新的
	state := s.Agent.State()
	toolSet := make([]*agent.AgentTool, 0, len(state.Tools)+1)
	for _, t := range state.Tools {
		if t.Name != "skill" {
			toolSet = append(toolSet, t)
		}
	}
	if len(fresh) > 0 {
		toolSet = append(toolSet, skills.Tool(fresh))
	}
	s.Agent.SetTools(toolSet)
	s.Agent.SetSystemPrompt(s.buildSystemPrompt(s.customPrompt))
}

// refreshCurrentModel re-points the agent at the freshly loaded catalog entry
// for the current model, so updated prices apply to new requests. The model
// identity (provider/id) is unchanged; a model that disappeared from
// models.json keeps running on its previous definition.
func (s *AgentSession) refreshCurrentModel() {
	cur := s.Agent.State().Model
	if cur == nil || s.ModelRuntime == nil {
		return
	}
	if fresh, ok := s.ModelRuntime.Models.GetModel(cur.Provider, cur.ID); ok {
		s.Agent.SetModel(fresh)
	}
}

// reloadPermissions reloads the permission policy and re-wires the LLM
// approver to match the new policy.
func (s *AgentSession) reloadPermissions() error {
	policy, err := permissions.LoadPolicy(permissions.DefaultPaths(s.paths.AgentDir, s.paths.projectDir(s.Cwd))...)
	if err != nil {
		return err
	}
	if s.permissions == nil {
		s.permissions = permissions.NewDecider(policy, s.Cwd, nil)
	} else {
		s.permissions.SetPolicy(policy)
	}
	if policy.LLMApproval.Enabled {
		s.permissions.SetApprover(&LLMApprover{
			Runtime:   s.ModelRuntime,
			Model:     s.Agent.State().Model,
			ModelSpec: policy.LLMApproval.Model,
		})
	} else {
		s.permissions.SetApprover(nil)
	}
	return nil
}

// Abort cancels the current run.
func (s *AgentSession) Abort() {
	s.Agent.Abort()
}

// WaitForIdle blocks until the current run completes.
func (s *AgentSession) WaitForIdle() {
	s.Agent.WaitForIdle()
}

// CurrentMessages returns the transcript.
func (s *AgentSession) CurrentMessages() []*ai.Message {
	return s.Agent.State().Messages
}

// currentSession returns the active session, guarded so a concurrent
// /new or session switch never tears a reader.
func (s *AgentSession) CurrentSession() *session.Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Session
}

// NewSession starts a fresh, empty session in the current working directory,
// resetting the agent transcript, system prompt, and tool session context.
// It is an error while a run is in flight.
func (s *AgentSession) NewSession() error {
	if s.Agent.State().IsStreaming {
		return errors.New("agent is busy")
	}
	sess, err := s.SessionManager.CreateSession(s.Cwd)
	if err != nil {
		return err
	}
	return s.activateSession(sess)
}

// NewSessionIn 在指定工作目录开新会话（web 控制台的项目切换入口），空 cwd
// 等价于 NewSession。目录必须存在，切换链路（cwdCell/权限/系统提示词）由
// activateSession 统一处理。
func (s *AgentSession) NewSessionIn(cwd string) error {
	if s.Agent.State().IsStreaming {
		return errors.New("agent is busy")
	}
	sess, err := s.createSessionIn(cwd)
	if err != nil {
		return err
	}
	return s.activateSession(sess)
}

// ForkNewIn 同 ForkNew，但在指定工作目录开新会话（多窗口模式的路径）。
func (s *AgentSession) ForkNewIn(cwd string) (*AgentSession, error) {
	sess, err := s.createSessionIn(cwd)
	if err != nil {
		return nil, err
	}
	return s.forkTo(sess)
}

// createSessionIn 校验并准备目标目录，空 cwd 用当前会话目录
func (s *AgentSession) createSessionIn(cwd string) (*session.Session, error) {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return s.SessionManager.CreateSession(s.Cwd)
	}
	abs, err := filepath.Abs(cwd)
	if err != nil {
		return nil, err
	}
	if info, err := os.Stat(abs); err != nil || !info.IsDir() {
		return nil, errors.New("not a directory: " + abs)
	}
	return s.SessionManager.CreateSession(abs)
}

// SwitchSession loads an existing session (by id or file path) and makes it
// active. With strict=false the process working directory moves to the
// session's directory, so sessions recorded elsewhere run their tool calls in
// the right place (used by the web console). With strict=true switches are
// limited to sessions recorded in the current directory (used by the TUI).
func (s *AgentSession) SwitchSession(idOrPath string, strict bool) error {
	if s.Agent.State().IsStreaming {
		return errors.New("agent is busy")
	}
	idOrPath = strings.TrimSpace(idOrPath)
	if idOrPath == "" {
		return errors.New("empty session id")
	}
	target, err := s.resolveSession(idOrPath)
	if err != nil {
		return err
	}
	if strict && target.Header.Cwd != s.Cwd {
		return fmt.Errorf("session %s 的工作目录(%s)与当前目录(%s)不一致，TUI 仅支持同目录会话",
			target.Header.ID, target.Header.Cwd, s.Cwd)
	}
	return s.activateSession(target)
}

// OpenSession switches to an existing session in the current working
// directory only (TUI use).
func (s *AgentSession) OpenSession(idOrPath string) error {
	return s.SwitchSession(idOrPath, true)
}

// ListSessions returns the persisted session summaries (newest first).
func (s *AgentSession) ListSessions() ([]session.SessionSummary, error) {
	return s.SessionManager.ListSessions()
}

// DeleteSession removes a persisted session by id or file path. The
// currently active session is protected.
func (s *AgentSession) DeleteSession(idOrPath string) error {
	idOrPath = strings.TrimSpace(idOrPath)
	if idOrPath == "" {
		return errors.New("empty session id")
	}
	target, err := s.resolveSession(idOrPath)
	if err != nil {
		return err
	}
	if target.Header.ID == s.CurrentSession().Header.ID {
		return errors.New("不能删除当前会话")
	}
	return s.SessionManager.DeleteSession(target.FilePath)
}

// RewriteTurn rewinds the conversation to the messageSeq-th user message
// (0-based, counting the compaction-aware message view) and replaces it with
// newText: everything from that message onward is dropped, the session leaf
// is rebased so the rewritten turn branches from the kept history, and the
// agent transcript is reset to the retained messages. The caller then sends
// the edited text (e.g. via Prompt) to re-run from there. Returns the kept
// transcript.
func (s *AgentSession) RewriteTurn(messageSeq int, newText string) ([]*ai.Message, error) {
	if s.Agent.State().IsStreaming {
		return nil, errors.New("agent is busy")
	}
	newText = strings.TrimSpace(newText)
	if newText == "" {
		return nil, errors.New("empty message")
	}
	keep, keepEnd, err := rewritePlan(s.Session.ContextEntries(), messageSeq)
	if err != nil {
		return nil, err
	}
	entries := s.Session.ContextEntries()
	leafID := ""
	if keepEnd > 0 && keepEnd <= len(entries) {
		leafID = entries[keepEnd-1].ID
	}
	s.Session.Branch(leafID)
	s.Agent.SetMessages(keep)
	s.Agent.ResetQueues()

	s.mu.Lock()
	s.overflowRecoveryAttempted = false
	s.compactInProgress = false
	s.mu.Unlock()
	return keep, nil
}

// rewritePlan maps a user-message ordinal over the compaction-aware message
// view back to the entry boundary: it returns the messages to keep (before
// the target) and the number of leading entries they correspond to. Compaction
// and branch summaries count as user messages in the view, matching what the
// UIs display.
func rewritePlan(entries []*session.SessionEntry, messageSeq int) ([]*ai.Message, int, error) {
	msgs, ends := contextEntriesToMessagesWithEnd(entries)
	target := -1
	seen := 0
	for i, m := range msgs {
		if m.Role == ai.RoleUser {
			if seen == messageSeq {
				target = i
				break
			}
			seen++
		}
	}
	if target < 0 {
		return nil, 0, fmt.Errorf("用户消息位置 %d 无效", messageSeq)
	}
	keepEnd := 0
	if target > 0 {
		keepEnd = ends[target-1]
	}
	return msgs[:target], keepEnd, nil
}

// contextEntriesToMessagesWithEnd converts entries to messages and records,
// for each message, the entry index one past the last entry that produced it
// (so entries[:end] yield messages[:i+1]).
func contextEntriesToMessagesWithEnd(entries []*session.SessionEntry) ([]*ai.Message, []int) {
	var msgs []*ai.Message
	var ends []int
	for j, e := range entries {
		switch e.Type {
		case session.EntryMessage:
			if e.Message != nil {
				msgs = append(msgs, e.Message)
				ends = append(ends, j+1)
			}
		case session.EntryCompaction, session.EntryBranchSummary, session.EntryCustomMessage:
			msg := &ai.Message{Role: ai.RoleUser, Timestamp: e.Timestamp}
			switch e.Type {
			case session.EntryCompaction:
				msg.Content = []ai.ContentBlock{ai.TextBlock("<compaction-summary>\n" + e.Summary + "\n</compaction-summary>")}
			case session.EntryBranchSummary:
				msg.Content = []ai.ContentBlock{ai.TextBlock("<branch-summary>\n" + e.Summary + "\n</branch-summary>")}
			default:
				msg.Content = e.Content
				msg.Details = e.Data
			}
			msgs = append(msgs, msg)
			ends = append(ends, j+1)
		}
	}
	return msgs, ends
}

// CurrentSessionID returns the active session id.
func (s *AgentSession) CurrentSessionID() string {
	return s.CurrentSession().Header.ID
}

// GetCwd returns the session working directory.
func (s *AgentSession) GetCwd() string { return s.Cwd }

// resolveSession finds a session by id or file path.
func (s *AgentSession) resolveSession(idOrPath string) (*session.Session, error) {
	if filepath.IsAbs(idOrPath) {
		return s.SessionManager.LoadSession(idOrPath)
	}
	// Fast path: session ids are embedded in the file name, so the target can
	// be located without scanning (and fully reading) every session file.
	if p := s.SessionManager.FindSessionFile(idOrPath); p != "" {
		return s.SessionManager.LoadSession(p)
	}
	summaries, err := s.SessionManager.ListSessions()
	if err != nil {
		return nil, err
	}
	for _, sm := range summaries {
		if sm.ID == idOrPath || sm.FilePath == idOrPath || filepath.Base(sm.FilePath) == idOrPath {
			return s.SessionManager.LoadSession(sm.FilePath)
		}
	}
	if s, err := s.SessionManager.LoadSession(filepath.Join(s.SessionManager.Dir(), idOrPath)); err == nil {
		return s, nil
	}
	return nil, fmt.Errorf("session not found: %s", idOrPath)
}

// activateSession swaps the active session: the tool working directory is
// rebound to the session's directory (per-agent, never the process cwd), then
// the transcript, system prompt, and tool session environment are rebuilt.
func (s *AgentSession) activateSession(sess *session.Session) error {
	if sess.Header.Cwd != s.Cwd {
		s.Cwd = sess.Header.Cwd
		s.cwdCell.Set(sess.Header.Cwd)
	}
	if s.permissions != nil {
		s.permissions.SetCwd(s.Cwd)
	}

	msgs := session.ContextEntriesToMessages(sess.ContextEntries())
	if s.ops != nil {
		s.ops.SessionID = sess.Header.ID
		s.ops.SessionFile = sess.FilePath
	}
	s.Agent.Reset()
	s.Agent.SetMessages(msgs)
	s.Agent.SetSystemPrompt(buildSystemPromptWithTools(s.customPrompt, s.Agent.State().Tools, s.Cwd, s.loadedSkills(), s.paths, s.identity))

	s.mu.Lock()
	s.Session = sess
	s.overflowRecoveryAttempted = false
	s.compactInProgress = false
	s.mu.Unlock()
	// 切换会话后重绑定期顾问（刷新会话 id、证据包路径与 loop 计数）
	s.installPeriodicAdvisor()
	return nil
}

// ForkNew creates a fresh empty session in this session's working directory
// and returns an INDEPENDENT AgentSession for it. The receiver is untouched,
// which lets a second UI (the web console) run its own conversation without
// disturbing the shared one. Forking copies static configuration only and
// never inspects the source agent's running state, so it is allowed while the
// source is mid-run — the web console opens another conversation while the
// TUI is busy, and the mesh slave forks a session per remote task while the
// local session is active (P0 requirement).
func (s *AgentSession) ForkNew() (*AgentSession, error) {
	sess, err := s.SessionManager.CreateSession(s.Cwd)
	if err != nil {
		return nil, err
	}
	return s.forkTo(sess)
}

// ForkSession resolves an existing session (by id or file path, any working
// directory) and returns an INDEPENDENT AgentSession bound to it. The
// receiver is untouched. Like ForkNew it only reads static configuration, so
// it is also valid while the source is streaming.
func (s *AgentSession) ForkSession(idOrPath string) (*AgentSession, error) {
	idOrPath = strings.TrimSpace(idOrPath)
	if idOrPath == "" {
		return nil, errors.New("empty session id")
	}
	target, err := s.resolveSession(idOrPath)
	if err != nil {
		return nil, err
	}
	return s.forkTo(target)
}

// inheritOptions 汇总 fork 继承的会话配置，两条 fork 路径共用；新增 Option
// 只改这一处，避免两条路径再次漂移
func (s *AgentSession) inheritOptions(sess *session.Session) AgentSessionOptions {
	state := s.Agent.State()
	return AgentSessionOptions{
		Cwd:              sess.Header.Cwd,
		Model:            state.Model,
		ThinkingLevel:    state.ThinkingLevel,
		CustomPrompt:     s.customPrompt,
		APIKey:           s.apiKey,
		SessionManager:   s.SessionManager,
		Session:          sess,
		ModelRuntime:     s.ModelRuntime,
		Compaction:       &s.compaction,
		AttachmentLimits: s.attachmentLimits,
		DisabledSkills:   s.disabledSkillsFn,
		Paths:            s.paths,
		Identity:         s.identity,
		Skills:           s.loadedSkills(),
		SkillsDirs:       s.skillsDirs,
		PromptTemplates:  s.promptTemplates,
		Logger:           s.logger,
	}
}

// forkTo builds a new AgentSession for the target session, cloning this
// session's configuration (model, thinking level, prompts, skills, API key).
func (s *AgentSession) forkTo(sess *session.Session) (*AgentSession, error) {
	agentOpts := s.inheritOptions(sess)
	agentOpts.Tools = s.customTools
	agentOpts.ExtraTools = s.extraTools
	fork, err := NewAgentSession(agentOpts)
	if err != nil {
		return nil, err
	}
	// Per-session tools (e.g. remote_agent, advisor) are rebuilt for the fork,
	// bound to the fork itself, so async results return to this session. The
	// factories are also inherited, so a fork-of-a-fork keeps building its own
	// instance instead of silently losing the tool.
	s.mu.Lock()
	builders := append([]func(*AgentSession) []*agent.AgentTool{}, s.extraToolsBuilders...)
	periodicBuilder := s.periodicAdvisorBuilder
	s.mu.Unlock()
	fork.extraToolsBuilders = builders
	for _, build := range builders {
		fork.addSessionTools(build(fork))
	}
	if periodicBuilder != nil {
		fork.SetPeriodicAdvisorBuilder(periodicBuilder)
	}
	// 工具组引用与挂载状态随 fork 继承：extraTools 已按挂载态复制，这里补上
	// 组引用与状态，fork 内的启停同样走 pending → Reload 生效。
	s.mu.Lock()
	fork.mu.Lock()
	if fork.toolGroups == nil {
		fork.toolGroups = map[string]*toolGroup{}
	}
	for name, g := range s.toolGroups {
		fork.toolGroups[name] = &toolGroup{tools: g.tools, mounted: g.mounted}
	}
	fork.mu.Unlock()
	s.mu.Unlock()
	return fork, nil
}

// ToolLevel is the built-in tool tier for an unattended fork (remote task,
// scheduled automation): which tools the worker may call.
type ToolLevel string

const (
	// ToolLevelReadOnly mounts only read/grep/find/ls (no writes, no bash).
	ToolLevelReadOnly ToolLevel = "readonly"
	// ToolLevelWrite adds write/edit (still no bash, no code): code runs
	// node/python3 with the user's full privileges and would bypass the tier.
	ToolLevelWrite ToolLevel = "write"
	// ToolLevelFull mounts every built-in tool (including bash); the local
	// permissions remain the final boundary (unattended ask defaults to deny).
	ToolLevelFull ToolLevel = "full"
)

// RemoteToolLevel is the legacy name of ToolLevel (kept as an alias for
// callers that still speak in terms of remote tasks).
type RemoteToolLevel = ToolLevel

// Legacy aliases.
const (
	RemoteReadOnly = ToolLevelReadOnly
	RemoteWrite    = ToolLevelWrite
	RemoteFull     = ToolLevelFull
)

// ForkOptions describes an independent session fork: a second window, a remote
// task, or an unattended automation run. Zero values inherit the receiver's
// configuration.
type ForkOptions struct {
	// Cwd 新建会话的工作目录（Session 为空时使用；空 = 当前会话目录）。
	Cwd string
	// Session 复用既有会话；nil = 新建。
	Session *session.Session
	// Kind 会话分类（"" = 普通会话；如 remote / automation），写入 Header.Kind。
	Kind string
	// Model 空 = 继承当前模型。
	Model *ai.Model
	// ToolLevel 非空时按档位构建内置工具集（无人值守任务用）。
	ToolLevel ToolLevel
	// Extra 追加工具（如 slave 的 contact_supervisor）。
	Extra []*agent.AgentTool
	// Unattended 无人值守：收紧权限策略，外部目录默认拒绝。
	Unattended bool
	// AllowExternalDirs 无人值守时仍允许访问的外部目录（如上传暂存区）。
	AllowExternalDirs []string
}

// Fork creates an INDEPENDENT AgentSession: a fresh session (or an existing
// one resumed for continuity) bound to its own cwd and tool set. The receiver
// is untouched and may be mid-run; the fork shares static configuration
// (settings, skills, prompts, API key, model runtime) but never the
// transcript. Unattended forks reject ask handlers and tighten the permission
// policy to deny outside directories by default.
func (s *AgentSession) Fork(opts ForkOptions) (*AgentSession, error) {
	sess := opts.Session
	if sess == nil {
		cwd := opts.Cwd
		if cwd == "" {
			cwd = s.Cwd
		}
		var err error
		sess, err = s.SessionManager.CreateSession(cwd)
		if err != nil {
			return nil, err
		}
	}
	if opts.Kind != "" {
		sess.Header.Kind = opts.Kind
	}
	cwd := sess.Header.Cwd

	var ops *tools.Operations
	if opts.ToolLevel != "" {
		// Tool operations are bound to the session's cwd and carry the session
		// identity (never the receiver's), so concurrent forks in different
		// directories never interfere.
		ops = tools.WithCwd(tools.LocalOperations(), tools.NewCwdCell(cwd))
		ops.EnvPrefix = s.identity.EnvPrefix
		ops.SessionID = sess.Header.ID
		ops.SessionFile = sess.FilePath
	}

	// The code tool's script-side calls route through the fork's own
	// permission policy and tools; resolved after construction below.
	var fork *AgentSession
	if ops != nil {
		ops.CodeCaller = func(name string, args map[string]any) (string, bool, error) {
			if fork == nil {
				return "agent not initialized", true, nil
			}
			return fork.codeToolCaller(name, args)
		}
	}

	agentOpts := s.inheritOptions(sess)
	if opts.Model != nil {
		agentOpts.Model = opts.Model
	}
	if opts.ToolLevel != "" {
		agentOpts.Tools = append(toolSetForLevel(ops, opts.ToolLevel), opts.Extra...)
	} else {
		agentOpts.Tools = s.customTools
		agentOpts.ExtraTools = opts.Extra
	}

	var err error
	fork, err = NewAgentSession(agentOpts)
	if err != nil {
		return nil, err
	}
	if opts.Unattended {
		// 无人值守会话收紧：外部目录默认拒绝（仅显式允许的目录例外），
		// 堵住只读档借 read 读凭据、写档借路径改写授权配置提权
		if base, perr := permissions.LoadPolicy(permissions.DefaultPaths(s.paths.AgentDir, s.paths.projectDir(cwd))...); perr == nil {
			fork.permissions.SetPolicy(permissions.UnattendedPolicy(base, opts.AllowExternalDirs...))
		}
	}
	return fork, nil
}

// ForkRemote creates an independent unattended session for a remote task.
func (s *AgentSession) ForkRemote(cwd string, level RemoteToolLevel, model *ai.Model, extra []*agent.AgentTool) (*AgentSession, error) {
	return s.Fork(ForkOptions{
		Cwd:               cwd,
		Kind:              SessionKindRemote,
		Model:             model,
		ToolLevel:         level,
		Extra:             extra,
		Unattended:        true,
		AllowExternalDirs: []string{s.paths.uploadsDir()},
	})
}

// ForkRemoteTo resumes an EXISTING session for a remote task (continuity):
// the transcript is restored and the new task is appended to it.
func (s *AgentSession) ForkRemoteTo(sess *session.Session, level RemoteToolLevel, model *ai.Model, extra []*agent.AgentTool) (*AgentSession, error) {
	return s.Fork(ForkOptions{
		Session:           sess,
		Model:             model,
		ToolLevel:         level,
		Extra:             extra,
		Unattended:        true,
		AllowExternalDirs: []string{s.paths.uploadsDir()},
	})
}

// ForkAutomation creates an independent session for a scheduled automation
// run. The automation tool itself is never part of the built-ins, which is
// the physical recursion guard: an unattended run cannot create automations.
func (s *AgentSession) ForkAutomation(cwd string, model *ai.Model, level RemoteToolLevel) (*AgentSession, error) {
	return s.Fork(ForkOptions{
		Cwd:               cwd,
		Kind:              SessionKindAutomation,
		Model:             model,
		ToolLevel:         level,
		Unattended:        true,
		AllowExternalDirs: []string{s.paths.uploadsDir()},
	})
}

// toolSetForLevel builds the built-in tool set for a tool tier, bound to ops.
// code 不向无人值守任务挂载：它以用户全权限跑 node/python3，绕过权限层，
// write 级借它等同 full。
func toolSetForLevel(ops *tools.Operations, level ToolLevel) []*agent.AgentTool {
	switch level {
	case ToolLevelWrite:
		return []*agent.AgentTool{
			tools.ReadTool(ops), tools.GrepTool(ops), tools.FindTool(ops), tools.LSTool(ops),
			tools.WriteTool(ops), tools.EditTool(ops),
		}
	case ToolLevelFull:
		return tools.AllTools(ops)
	default:
		return tools.ReadOnlyTools(ops)
	}
}

// ResolveSession loads a persisted session by id, file path, or basename
// (the mesh slave uses it to continue a previous remote-task session).
func (s *AgentSession) ResolveSession(idOrPath string) (*session.Session, error) {
	return s.resolveSession(idOrPath)
}

// SummarizeContext produces a context summary of the current session without
// modifying it (unlike Compact). The remote_agent tool uses it to prepare a
// "summary" snapshot for a remote task; the summary never enters the session
// transcript.
func (s *AgentSession) SummarizeContext() (string, error) {
	entries := s.Session.ContextEntries()
	return s.summarize(entries)
}

// RecentMessages returns the recent transcript messages, bounded by the
// compaction keep-recent token budget (the same bound used for fork
// snapshots). The remote_agent tool uses it to prepare a "fork" snapshot.
func (s *AgentSession) RecentMessages() []*ai.Message {
	entries := s.Session.ContextEntries()
	if cut, ok := compaction.FindCutPoint(entries, s.compaction.KeepRecentTokens); ok && cut > 0 {
		entries = entries[cut:]
	}
	return session.ContextEntriesToMessages(entries)
}

// checkCompaction evaluates the compaction triggers after a turn:
//  1. overflow: the assistant usage exceeded the context window → compact
//     and retry once (continue).
//  2. threshold: estimated context tokens exceed window - reserve → compact.
func (s *AgentSession) checkCompaction() {
	if !s.compaction.Enabled {
		return
	}
	s.mu.Lock()
	if s.compactInProgress {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()

	state := s.Agent.State()
	model := state.Model
	if model == nil || model.ContextWindow <= 0 {
		return
	}
	last := lastAssistantMessage(state.Messages)
	if last == nil || last.Usage == nil {
		return
	}

	// Overflow: usage exceeds the window. 标记的读改必须原子：Prompt 与
	// EventAgentEnd 会并发进入这里，裸读会让溢出重试触发两次
	s.mu.Lock()
	overflow := last.Usage.TotalTokens > model.ContextWindow && !s.overflowRecoveryAttempted
	if overflow {
		s.overflowRecoveryAttempted = true
	}
	s.mu.Unlock()
	if overflow {
		// Remove the overflow error message so the retry has clean context.
		s.removeLastMessage()
		if err := s.Compact(); err != nil {
			return
		}
		go func() {
			_ = s.Agent.Continue()
		}()
		return
	}

	// Threshold: estimated tokens exceed window - reserve. Compact 自带
	// compactInProgress 互斥，这里不需要再判一次
	if last.Usage.TotalTokens > 0 {
		ctxTokens := last.Usage.TotalTokens
		if compaction.ShouldCompact(ctxTokens, model.ContextWindow, s.compaction.ReserveTokens) {
			_ = s.Compact()
		}
	}
}

func (s *AgentSession) removeLastMessage() {
	msgs := s.Agent.State().Messages
	if len(msgs) > 0 {
		s.Agent.SetMessages(msgs[:len(msgs)-1])
	}
}

func lastAssistantMessage(messages []*ai.Message) *ai.Message {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == ai.RoleAssistant {
			return messages[i]
		}
	}
	return nil
}

// Compact summarizes the summarized portion of the context and rebuilds the
// agent transcript with the compaction entry.
func (s *AgentSession) Compact() error {
	s.mu.Lock()
	if s.compactInProgress {
		s.mu.Unlock()
		return nil
	}
	s.compactInProgress = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.compactInProgress = false
		s.mu.Unlock()
	}()

	entries := s.Session.ContextEntries()
	cut, ok := compaction.FindCutPoint(entries, s.compaction.KeepRecentTokens)
	if !ok || cut < 1 {
		return nil // nothing to compact
	}
	toSummarize := entries[:cut]
	kept := entries[cut:]

	// Build the summary with an independent LLM call.
	summary, err := s.summarize(toSummarize)
	if err != nil {
		return fmt.Errorf("compaction summarization failed: %w", err)
	}

	firstKept := ""
	if len(kept) > 0 {
		firstKept = kept[0].ID
	}
	compactionEntry := &session.SessionEntry{
		Type:             session.EntryCompaction,
		Summary:          summary,
		FirstKeptEntryID: firstKept,
		TokensBefore:     sumTokens(entries),
	}
	if err := s.Session.AppendCustomEntry(compactionEntry); err != nil {
		return err
	}

	// Rebuild the agent transcript from the compaction-aware context.
	messages := session.ContextEntriesToMessages(s.Session.ContextEntries())
	s.Agent.SetMessages(messages)
	s.Agent.ResetQueues()
	// 摘要冲掉了原始诉求，下个请求必须复述一次
	s.mu.Lock()
	s.remindGoal = true
	s.mu.Unlock()
	if p := s.PeriodicAdvisor(); p != nil {
		p.OnBoundary(advisor.BoundaryCompaction)
	}
	return nil
}

// summarize calls the LLM with the summarization prompt. The call does not
// enter the session transcript.
func (s *AgentSession) summarize(entries []*session.SessionEntry) (string, error) {
	state := s.Agent.State()
	model := state.Model
	if model == nil {
		return "", errors.New("no model selected")
	}
	previous := previousSummary(entries)
	prompt := compaction.BuildSummarizationPrompt(entries, previous)

	// 网关挂住时不能让 compactInProgress 永久为真：超时即放弃本次压缩
	reqCtx, cancel := context.WithTimeout(context.Background(), summarizeTimeout)
	defer cancel()

	ctx := &ai.Context{
		SystemPrompt: compaction.SummarizationSystemPrompt,
		Messages:     []*ai.Message{ai.NewUserTextMessage(prompt)},
	}
	stream := s.ModelRuntime.Models.Stream(model, ctx, &ai.StreamOptions{
		APIKey:    s.apiKey,
		Context:   reqCtx,
		Reasoning: "off",
		MaxTokens: 12000,
	})
	var text strings.Builder
	err := stream.Range(func(ev ai.AssistantMessageEvent) error {
		// Partial 是累积消息，按 delta 累加才不会把已生成的全文重复拼接
		if ev.Type == ai.EventTextDelta {
			text.WriteString(ev.Delta)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	msg, err := stream.Result()
	if err != nil {
		return "", err
	}
	if msg.StopReason == ai.StopReasonError || msg.StopReason == ai.StopReasonAborted {
		return "", errors.New(msg.ErrorMessage)
	}
	if text.Len() == 0 {
		text.WriteString(msg.Text())
	}
	return strings.TrimSpace(text.String()), nil
}

func previousSummary(entries []*session.SessionEntry) string {
	for _, e := range entries {
		if e.Type == session.EntryCompaction && e.Summary != "" {
			return e.Summary
		}
	}
	return ""
}

func sumTokens(entries []*session.SessionEntry) int {
	total := 0
	for _, e := range entries {
		total += compaction.EstimateEntryTokens(e)
	}
	return total
}
