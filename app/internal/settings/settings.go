package settings

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"

	"github.com/Cheivin/agentkit/advisor"
	"github.com/Cheivin/agentkit/compaction"
	"github.com/Cheivin/doge-agent/components/uploads"
)

// WebSettings configures the optional web console (settings.json "web").
// CLI flags (--web/--port/--web-host/--web-token/--no-tui/--web-cors) take
// precedence; these are the defaults when the flags are absent.
type WebSettings struct {
	Enabled bool   `json:"enabled,omitempty"`
	Host    string `json:"host,omitempty"`
	Port    int    `json:"port,omitempty"`
	Token   string `json:"token,omitempty"`
	NoTui   bool   `json:"noTui,omitempty"`
	// CorsOrigins allows browser origins to call the API cross-origin (a web
	// UI deployed separately from the doge process). "*" allows every origin;
	// empty keeps the same-origin-only default.
	CorsOrigins []string `json:"corsOrigins,omitempty"`
}

// UploadSettings configures the upload staging area (settings.json "uploads"):
// size limits, quota and retention for ~/.doge/agent/uploads. Zero values fall
// back to uploads.DefaultConfig.
type UploadSettings struct {
	MaxRequestBytes     int64 `json:"maxRequestBytes,omitempty"`
	MaxFileBytes        int64 `json:"maxFileBytes,omitempty"`
	QuotaBytes          int64 `json:"quotaBytes,omitempty"`
	RetentionDays       int   `json:"retentionDays,omitempty"`
	MaxImageInlineBytes int64 `json:"maxImageInlineBytes,omitempty"`
	MaxTextInlineBytes  int64 `json:"maxTextInlineBytes,omitempty"`
}

// AutomationSettings 定时任务调度配置（settings.json "automation" 节，零值取
// automation 包默认值）。只在全局 settings 生效——定时任务自带 cwd，不随项目拆分。
// Enabled 用指针：nil（未写）= 启用（部分配置块如 {"runTimeoutMinutes":120}
// 不得静默停用调度器），显式 false 才停用
type AutomationSettings struct {
	Enabled              *bool `json:"enabled,omitempty"`
	MaxConcurrentRuns    int   `json:"maxConcurrentRuns,omitempty"`
	RunTimeoutMinutes    int   `json:"runTimeoutMinutes,omitempty"`
	HistoryRetentionDays int   `json:"historyRetentionDays,omitempty"`
	MaxAutomations       int   `json:"maxAutomations,omitempty"`
}

// AdvisorSettings 顾问模式配置（settings.json "advisor" 节）。Model 非空即启用：
// - on-demand（默认）：挂载无参数 advisor() 工具，由主模型自决何时咨询；
// - periodic（兼容 proactive）：不挂载工具，运行时按 loop 计数定期审阅 + 回复前终审。
// 顾问请求不传工具、不进主转录，但会把完整对话（含工具结果与图片）发给顾问
// 模型供应商并按其计费——开启即视为接受这一点。
type AdvisorSettings struct {
	Model           string   `json:"model,omitempty"`           // provider/model[:thinking]
	Mode            string   `json:"mode,omitempty"`            // on-demand（默认）| periodic（兼容 proactive）
	Form            string   `json:"form,omitempty"`            // 形态：evidence（默认，快照+证据包）| snapshot（① 快照）| verifiable（③ 可查证，只读 ReAct）
	EveryNLoops     int      `json:"everyNLoops,omitempty"`     // 定期模式每 N 个 loop 审一次，0 = 5
	SegmentSize     int      `json:"segmentSize,omitempty"`     // 定期模式分段兜底值，0 = 10
	ReadWeight      *float64 `json:"readWeight,omitempty"`      // 定期模式只读动作权重；nil = 护栏启用时取 0
	MaxFinalRejects int      `json:"maxFinalRejects,omitempty"` // 同一回合终审未通过熔断上限，0 = 4
	MaxTokens       int      `json:"maxTokens,omitempty"`       // 顾问输出上限，0 = 适配器按窗口推导
	TimeoutSeconds  int      `json:"timeoutSeconds,omitempty"`  // 单次咨询上限，0 = 5 分钟
	// Evidence 是否附带证据包（改动台账 + 最近命令输出，从会话文件派生）。
	// 指针：nil（未写）= 启用，显式 false 才关掉以省顾问输入 token。
	// form=snapshot 时忽略证据包（① 形态无地面真值）。
	Evidence *bool `json:"evidence,omitempty"`
	// MaxSteps ③ 形态步数闸（顾问自查的工具轮次上限），0 = 8
	MaxSteps int `json:"maxSteps,omitempty"`
}

// 顾问形态取值
const (
	// AdvisorFormSnapshot ① 快照评审（无工具，成本最低）
	AdvisorFormSnapshot = "snapshot"
	// AdvisorFormEvidence ② 快照 + 证据包（默认，按需模式的地面真值来源）
	AdvisorFormEvidence = "evidence"
	// AdvisorFormVerifiable ③ 可查证（只读 ReAct 循环，编码宿主定期/终审可作默认）
	AdvisorFormVerifiable = "verifiable"
)

// EffectiveForm 归一化顾问形态：verifiable / snapshot / evidence（默认）
func (a *AdvisorSettings) EffectiveForm() string {
	if a == nil {
		return AdvisorFormEvidence
	}
	switch strings.ToLower(strings.TrimSpace(a.Form)) {
	case AdvisorFormSnapshot:
		return AdvisorFormSnapshot
	case AdvisorFormVerifiable:
		return AdvisorFormVerifiable
	default:
		return AdvisorFormEvidence
	}
}

// EffectiveMode 归一化顾问介入方式：periodic / proactive → periodic，其余 → on-demand
func (a *AdvisorSettings) EffectiveMode() string {
	if a == nil {
		return advisor.ModeOnDemand
	}
	return NormalizeAdvisorMode(a.Mode)
}

// NormalizeAdvisorMode 归一化顾问模式字符串（CLI 与 settings 共用）
func NormalizeAdvisorMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case advisor.ModePeriodic, "proactive":
		return advisor.ModePeriodic
	default:
		return advisor.ModeOnDemand
	}
}

// EvidenceEnabled 返回证据包开关：nil = 启用
func (a *AdvisorSettings) EvidenceEnabled() bool {
	return a == nil || a.Evidence == nil || *a.Evidence
}

// AutomationEnabled 返回调度开关：nil = 启用
func (a *AutomationSettings) AutomationEnabled() bool {
	return a == nil || a.Enabled == nil || *a.Enabled
}

// Settings following the settings.json (a subset): global + project merged,
// project wins.
type Settings struct {
	DefaultProvider      string `json:"defaultProvider,omitempty"`
	DefaultModel         string `json:"defaultModel,omitempty"`
	DefaultThinkingLevel string `json:"defaultThinkingLevel,omitempty"`

	Compaction *compaction.CompactionSettings `json:"compaction,omitempty"`

	// StreamIdleSeconds bounds how long a provider may go silent (no data on an
	// open connection, or no response headers) before the stream aborts as
	// stalled. 0 uses the default (120s). Applies process-wide at startup.
	StreamIdleSeconds int `json:"streamIdleSeconds,omitempty"`

	// LogLevel sets the diagnostic log verbosity: debug|info|warn|error|off
	// (default info). The --log-level flag overrides it.
	LogLevel string `json:"logLevel,omitempty"`

	// DisabledSkills 全局禁用的技能名：会话加载技能时剔除，模型不可见也不可调用
	DisabledSkills []string `json:"disabledSkills,omitempty"`

	Web *WebSettings `json:"web,omitempty"`

	Uploads *UploadSettings `json:"uploads,omitempty"`

	Automation *AutomationSettings `json:"automation,omitempty"`

	// Advisor 顾问模式；nil 或 Model 为空 = 不启用
	Advisor *AdvisorSettings `json:"advisor,omitempty"`
}

// SettingsManager loads global + project settings with deep merge (project
// wins), following the settings-manager.
type SettingsManager struct {
	GlobalPath  string
	ProjectPath string
	Settings    Settings
}

// LoadSettings reads and merges the global and project settings files.
func LoadSettings(globalPath, projectPath string) (*SettingsManager, error) {
	m := &SettingsManager{GlobalPath: globalPath, ProjectPath: projectPath}
	global, err := readSettingsFile(globalPath)
	if err != nil {
		return nil, err
	}
	project, err := readSettingsFile(projectPath)
	if err != nil {
		return nil, err
	}
	m.Settings = mergeSettings(global, project)
	return m, nil
}

func readSettingsFile(path string) (Settings, error) {
	var s Settings
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return s, nil
		}
		return s, err
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return s, err
	}
	return s, nil
}

// ReadSettingsFile 读取单个 settings 文件（缺失视为空）。供需要区分全局/
// 项目两层的写路径使用——合并视图会掩盖字段实际所在层。
func ReadSettingsFile(path string) (Settings, error) {
	return readSettingsFile(path)
}

// mergeSettings deep-merges project over global (scalar fields: project wins;
// struct fields: recursive).
func mergeSettings(global, project Settings) Settings {
	if project.DefaultProvider != "" {
		global.DefaultProvider = project.DefaultProvider
	}
	if project.DefaultModel != "" {
		global.DefaultModel = project.DefaultModel
	}
	if project.DefaultThinkingLevel != "" {
		global.DefaultThinkingLevel = project.DefaultThinkingLevel
	}
	if project.Compaction != nil {
		global.Compaction = project.Compaction
	}
	if project.StreamIdleSeconds > 0 {
		global.StreamIdleSeconds = project.StreamIdleSeconds
	}
	if project.DisabledSkills != nil {
		global.DisabledSkills = project.DisabledSkills
	}
	if project.Web != nil {
		global.Web = project.Web
	}
	if project.Uploads != nil {
		global.Uploads = project.Uploads
	}
	if project.Automation != nil {
		global.Automation = project.Automation
	}
	if project.Advisor != nil {
		global.Advisor = project.Advisor
	}
	return global
}

// WebConfig returns the effective web console settings (nil when unset).
func (s *SettingsManager) WebConfig() *WebSettings {
	if s == nil {
		return nil
	}
	return s.Settings.Web
}

// UploadsConfig 返回生效的上传配置（未配置时全取默认值）
func (s *SettingsManager) UploadsConfig() uploads.Config {
	if s == nil || s.Settings.Uploads == nil {
		return uploads.DefaultConfig()
	}
	u := s.Settings.Uploads
	return uploads.Config{
		MaxRequestBytes:     u.MaxRequestBytes,
		MaxFileBytes:        u.MaxFileBytes,
		QuotaBytes:          u.QuotaBytes,
		RetentionDays:       u.RetentionDays,
		MaxImageInlineBytes: u.MaxImageInlineBytes,
		MaxTextInlineBytes:  u.MaxTextInlineBytes,
	}.WithDefaults()
}

// AutomationConfig 返回生效的定时任务设置（未配置时为 nil，由 automation
// 包补默认值）
func (s *SettingsManager) AutomationConfig() *AutomationSettings {
	if s == nil {
		return nil
	}
	return s.Settings.Automation
}

// AdvisorConfig 返回生效的顾问设置（未配置或未指定模型时为 nil = 不启用）
func (s *SettingsManager) AdvisorConfig() *AdvisorSettings {
	if s == nil || s.Settings.Advisor == nil || s.Settings.Advisor.Model == "" {
		return nil
	}
	return s.Settings.Advisor
}

// Compaction returns the effective compaction settings with defaults.
func (s *SettingsManager) Compaction() compaction.CompactionSettings {
	if s.Settings.Compaction != nil {
		c := *s.Settings.Compaction
		if c.ReserveTokens == 0 {
			c.ReserveTokens = compaction.DefaultCompactionSettings().ReserveTokens
		}
		if c.KeepRecentTokens == 0 {
			c.KeepRecentTokens = compaction.DefaultCompactionSettings().KeepRecentTokens
		}
		return c
	}
	return compaction.DefaultCompactionSettings()
}

// SaveSettings 覆盖写一份 settings 文件
func SaveSettings(path string, s Settings) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o600)
}

// SetSkillEnabled 全局启停技能：禁用追加（去重）、启用移除，写回全局 settings.json
func SetSkillEnabled(settingsFile, name string, enabled bool) error {
	if settingsFile == "" {
		return errors.New("no global settings file configured")
	}
	s, err := readSettingsFile(settingsFile)
	if err != nil {
		return err
	}
	if enabled {
		s.DisabledSkills = slices.DeleteFunc(s.DisabledSkills, func(v string) bool { return v == name })
	} else if !slices.Contains(s.DisabledSkills, name) {
		s.DisabledSkills = append(s.DisabledSkills, name)
	}
	return SaveSettings(settingsFile, s)
}

// DisabledSkillSet 全局+项目 settings 合并后的禁用技能名集合
func DisabledSkillSet(globalPath, projectPath string) map[string]bool {
	m, err := LoadSettings(globalPath, projectPath)
	if err != nil {
		return nil
	}
	if len(m.Settings.DisabledSkills) == 0 {
		return nil
	}
	set := make(map[string]bool, len(m.Settings.DisabledSkills))
	for _, name := range m.Settings.DisabledSkills {
		set[name] = true
	}
	return set
}
