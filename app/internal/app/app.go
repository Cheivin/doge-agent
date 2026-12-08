// Package app 装配可复用的 agent 运行时：CLI 与桌面客户端共用同一套
// 设置→日志→模型→会话→技能→上传→mesh→MCP 启动序列，入口只做各自的
// 参数解析与运行模式分派。
package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/Cheivin/agentkit/loop/agent"
	"github.com/Cheivin/agentkit/loop/ai"
	"github.com/Cheivin/agentkit/models"
	"github.com/Cheivin/agentkit/prompts"
	"github.com/Cheivin/agentkit/session"
	"github.com/Cheivin/agentkit/skills"
	"github.com/Cheivin/doge-agent/app/internal/dogepaths"
	"github.com/Cheivin/doge-agent/app/internal/guide"
	"github.com/Cheivin/doge-agent/app/internal/logx"
	"github.com/Cheivin/doge-agent/app/internal/mesh"
	"github.com/Cheivin/doge-agent/app/internal/settings"
	"github.com/Cheivin/doge-agent/app/internal/web"
	"github.com/Cheivin/doge-agent/components/catalog"
	"github.com/Cheivin/doge-agent/components/uploads"
	"github.com/Cheivin/doge-agent/harness"
	"github.com/Cheivin/doge-agent/harness/automation"
	"github.com/Cheivin/doge-agent/mcp"
)

type (
	// Env 启动环境：工作目录与设置，装配前由 Prepare 准备
	Env struct {
		Cwd      string
		Settings *settings.SettingsManager
	}

	// Options 装配选项，语义对齐原 CLI 参数
	Options struct {
		Version      string // 构建版本，mesh/MCP 上报用
		Model        string // provider/model[:thinking]，空则用设置默认
		APIKey       string // API 密钥，覆盖存储/环境变量
		SystemPrompt string // 自定义系统提示词
		SessionID    string // 会话 id 或路径；--continue 时在最近会话里二次筛选
		Continue     bool   // 继续最近会话
		NoSession    bool   // 不持久化会话
		Skills       string // 额外技能目录
		Prompts      string // 额外提示词模板目录
		NoMcp        bool   // 禁用 MCP 服务器
		McpConfig    string // MCP 配置文件路径
		McpTrace     bool   // 追踪 MCP 请求响应
		Mesh         bool   // 启动 P2P mesh（需 -tags mesh 构建）
		MeshToken    string // mesh 网络令牌，覆盖 mesh.json
		Scheduler    bool   // 启动定时任务调度器（常驻进程形态：TUI/Web/桌面；print 即退不挂）
	}

	// App 装配产物：会话与各运行时组件
	App struct {
		Settings *settings.SettingsManager
		Runtime  *models.ModelRuntime
		Session  *harness.AgentSession
		MeshNode mesh.Mesh    // nil = 未启用
		MeshView web.MeshView // nil = 未启用
		Mcp      *mcp.Manager
		Uploads  *uploads.Store

		// Automation 定时任务管理面（Web/桌面/CLI 共用；工具与调度器在内部
		// 引用同一 store/runner）
		Automation *automation.API

		sweepCancel      context.CancelFunc
		meshCancel       context.CancelFunc
		automationCancel context.CancelFunc
	}
)

// Prepare 准备 agent 目录与设置（全局 + 项目）
func Prepare(cwd string) (*Env, error) {
	if err := dogepaths.EnsureAgentDir(); err != nil {
		return nil, err
	}
	settings, err := settings.LoadSettings(dogepaths.SettingsFile(), dogepaths.ProjectSettingsFile(cwd))
	if err != nil {
		return nil, err
	}
	return &Env{Cwd: cwd, Settings: settings}, nil
}

// SetupLog 初始化诊断日志；logLevel 为空时用设置里的 logLevel
func SetupLog(e *Env, version, logLevel string, consoleLog bool) error {
	if logLevel == "" {
		logLevel = e.Settings.Settings.LogLevel
	}
	lvl, err := logx.ParseLevel(logLevel)
	if err != nil {
		return err
	}
	return logx.Setup(logx.Options{
		Path:   dogepaths.LogFile(),
		Level:  lvl,
		Stderr: consoleLog,
		Banner: fmt.Sprintf("doge %s pid %d level %s", version, os.Getpid(), lvl),
	})
}

// Assemble 装配模型运行时、会话、技能、上传暂存区、mesh 与 MCP
func Assemble(e *Env, opts Options) (*App, error) {
	logger := logx.Default()
	// 模型运行时（认证 + 目录）；传输选项与日志随实例注入，不落进程全局
	auth := models.LoadAuthStore(dogepaths.AuthFile())
	aiOpts := ai.Options{
		UserAgent: dogeUserAgent(opts.Version),
		AuthHint:  "可在设置 → 密钥中添加，或将密钥写入 " + dogepaths.AuthFile() + "。",
		Logger:    logger,
	}
	if secs := e.Settings.Settings.StreamIdleSeconds; secs > 0 {
		d := time.Duration(secs) * time.Second
		aiOpts.StreamIdleTimeout = &d
	}
	runtime := models.NewModelRuntime(auth, aiOpts).UseBuiltin(catalog.RegisterAll).UseDefault("openai/gpt-5.2")
	if err := runtime.AddCustomModels(dogepaths.ModelsFile()); err != nil {
		return nil, err
	}

	// 解析模型。显式 --model 解析失败照常报错退出（用户显式意图）；settings
	// 默认模型指向已删除/改名的条目时降级到 fallback 链（models.json 第一个
	// 自定义模型 → 内置默认），绝不因配置漂移拒绝启动
	var model *ai.Model
	var thinking string
	var err error
	switch {
	case opts.Model != "":
		model, thinking, err = runtime.ResolveModel(opts.Model)
	case e.Settings.Settings.DefaultProvider != "" && e.Settings.Settings.DefaultModel != "":
		model, _ = runtime.ResolveDefaultWithFallback(e.Settings.Settings.DefaultProvider, e.Settings.Settings.DefaultModel)
		if model == nil {
			return nil, errors.New("no models available")
		}
	default:
		model, thinking, err = runtime.DefaultModel()
	}
	if err != nil {
		return nil, err
	}
	if thinking == "" {
		thinking = e.Settings.Settings.DefaultThinkingLevel
	}

	// 会话选择
	manager := session.NewSessionManager(dogepaths.SessionsDir(), logger)
	var session *session.Session
	switch {
	case opts.NoSession:
		session, _ = manager.CreateSession(e.Cwd)
	case opts.Continue:
		summaries, listErr := manager.ListSessions()
		if listErr != nil || len(summaries) == 0 {
			return nil, errors.New("no previous sessions found")
		}
		target := summaries[0]
		if opts.SessionID != "" {
			for _, s := range summaries {
				if s.ID == opts.SessionID || s.FilePath == opts.SessionID {
					target = s
					break
				}
			}
		}
		session, err = manager.LoadSession(target.FilePath)
		if err != nil {
			return nil, err
		}
	case opts.SessionID != "":
		if filepath.IsAbs(opts.SessionID) {
			session, err = manager.LoadSession(opts.SessionID)
		} else {
			session, err = manager.LoadSession(filepath.Join(dogepaths.SessionsDir(), opts.SessionID))
		}
		if err != nil {
			return nil, err
		}
	default:
		session, _ = manager.CreateSession(e.Cwd)
	}

	// 技能和提示词模板
	skillDirs := dogepaths.SkillsDirs(e.Cwd)
	if opts.Skills != "" {
		skillDirs = []string{opts.Skills}
	}
	loaded := skills.LoadSkills(skillDirs...)
	templates := prompts.LoadPromptTemplates(dogepaths.PromptTemplateDirs(e.Cwd)...)
	if opts.Prompts != "" {
		templates = prompts.LoadPromptTemplates(opts.Prompts)
	}

	// 上传暂存区：web 与 mesh 共用（settings.uploads 节配置，未配置取默认值）。
	// 周期清理挂在这里而不是 web server：TUI-only / mesh-only 同样生效
	uploadStore := uploads.NewStore(dogepaths.UploadsDir(), e.Settings.UploadsConfig(), logger)
	sweepCtx, sweepCancel := context.WithCancel(context.Background())
	uploadStore.StartSweep(sweepCtx)

	// Mesh：会话前构建节点（后台），以便注入工具
	var meshNode mesh.Mesh
	var meshCancel context.CancelFunc
	var meshTools []*agent.AgentTool
	if opts.Mesh || opts.MeshToken != "" {
		meshNode, meshCancel, meshTools = startMesh(opts, loaded, model, uploadStore)
	}

	// Automation：定时任务存储 + automation 工具（无任务文件时工具仍注册——
	// list 返回空、create 可用，功能可发现性优先）。执行器绑定会话后经 deps
	// 指针回填（工具闭包执行期才读）；调度器只在常驻进程形态挂载（print 即
	// 退不挂），settings.automation.enabled=false 可整体停用
	autoSettings := e.Settings.AutomationConfig()
	autoCfg := automation.DefaultConfig()
	if autoSettings != nil {
		autoCfg = automation.ConfigFromValues(autoSettings.MaxConcurrentRuns, autoSettings.RunTimeoutMinutes,
			autoSettings.HistoryRetentionDays, autoSettings.MaxAutomations)
	}
	autoStore := automation.NewStore(dogepaths.AutomationsFile(), autoCfg, logger)
	autoDeps := &automation.ToolDeps{Store: autoStore}

	compactionCfg := e.Settings.Compaction()
	uploadCfg := e.Settings.UploadsConfig()
	sess, err := harness.NewAgentSession(harness.AgentSessionOptions{
		Cwd:        e.Cwd,
		Paths:      dogepaths.Layout(),
		Identity:   dogepaths.Identity(),
		Compaction: &compactionCfg,
		AttachmentLimits: harness.AttachmentLimits{
			MaxImageInlineBytes: uploadCfg.MaxImageInlineBytes,
			MaxTextInlineBytes:  uploadCfg.MaxTextInlineBytes,
		},
		DisabledSkills: func() map[string]bool {
			return settings.DisabledSkillSet(dogepaths.SettingsFile(), dogepaths.ProjectSettingsFile(e.Cwd))
		},
		Model:           model,
		ThinkingLevel:   thinking,
		CustomPrompt:    opts.SystemPrompt,
		APIKey:          opts.APIKey,
		SessionManager:  manager,
		Session:         session,
		ModelRuntime:    runtime,
		Logger:          logger,
		Skills:          loaded,
		SkillsDirs:      skillDirs,
		PromptTemplates: templates,
		// 内置 guide 工具：用法/配置/功能问题按模块查询内置指南（恒可用，
		// 独立部署无仓库文档也能答）；mesh 工具随构建与会话注入；automation
		// 工具恒注册（调度器不开也能 create/list，跑不跑由常驻进程决定）
		ExtraTools: append([]*agent.AgentTool{guide.Tool(), automation.Tool(autoDeps)}, meshTools...),
	})
	if err != nil {
		closeMesh(meshNode, meshCancel)
		sweepCancel()
		return nil, err
	}

	// P3/P4：挂载 agent 协作层，注入远程工具，暴露 mesh 视图
	var meshView web.MeshView
	if meshNode != nil {
		meshView = attachMeshCollab(meshNode, sess, meshTools, uploadStore)
	}

	// MCP：发现配置，构建代理+直接工具，挂载到会话
	mcpMgr := mcp.New(mcp.Options{
		Logger:     logger,
		AgentDir:   dogepaths.AgentDir(),
		Cwd:        e.Cwd,
		ProjectDir: dogepaths.ProjectDirName(),
		ClientName: "doge",
		ConfigPath: opts.McpConfig,
		NoMcp:      opts.NoMcp,
		Trace:      opts.McpTrace,
		Version:    opts.Version,
	})
	if err := mcpMgr.Discover(); err != nil {
		fmt.Fprintf(os.Stderr, "doge: warning: mcp config: %v\n", err)
	}
	sess.SetMcpTools(mcpMgr.BuildTools())

	// 定时任务：执行器绑定共享会话（fork 模板 + 回注目标），调度器随
	// opts.Scheduler 挂载（常驻形态），cancel 收口进 App；管理面恒装配
	// （Web/桌面/CLI 入口共用，print 模式也可用）
	autoDeps.Runner = automation.NewRunner(autoStore, sess, dogepaths.AutomationsDir(), autoCfg)
	autoDeps.Session = sess
	autoAPI := automation.NewAPI(autoStore, autoDeps.Runner)
	var automationCancel context.CancelFunc
	if opts.Scheduler && autoSettings.AutomationEnabled() {
		autoCtx, cancel := context.WithCancel(context.Background())
		automationCancel = cancel
		automation.NewScheduler(autoStore, autoDeps.Runner).Start(autoCtx)
	}

	return &App{
		Settings:         e.Settings,
		Runtime:          runtime,
		Session:          sess,
		MeshNode:         meshNode,
		MeshView:         meshView,
		Mcp:              mcpMgr,
		Uploads:          uploadStore,
		Automation:       autoAPI,
		sweepCancel:      sweepCancel,
		meshCancel:       meshCancel,
		automationCancel: automationCancel,
	}, nil
}

// Close 收尾：停 mesh、停定时任务调度、关 MCP、停上传清理，幂等
func (a *App) Close() {
	closeMesh(a.MeshNode, a.meshCancel)
	a.meshCancel = nil
	a.MeshNode = nil
	if a.automationCancel != nil {
		a.automationCancel()
		a.automationCancel = nil
	}
	if a.sweepCancel != nil {
		a.sweepCancel()
		a.sweepCancel = nil
	}
	if a.Mcp != nil {
		a.Mcp.Close()
		a.Mcp = nil
	}
}
