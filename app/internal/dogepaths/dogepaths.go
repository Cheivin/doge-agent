package dogepaths

import (
	"os"
	"path/filepath"

	"github.com/Cheivin/doge-agent/harness"
)

// Package dogepaths doge-agent 的默认目录布局：~/.doge/agent（DOGE_CODING_AGENT_DIR
// 可覆盖）。这些约定是 doge 的业务选择，不属于库——库通过 harness.Paths 接收。

const configDirName = ".doge"

// ProjectDirName 返回 doge 的项目配置目录名（".doge"）。
func ProjectDirName() string { return configDirName }

// AgentDir returns ~/.doge/agent (or DOGE_CODING_AGENT_DIR).
func AgentDir() string {
	if v := os.Getenv("DOGE_CODING_AGENT_DIR"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".doge/agent"
	}
	return filepath.Join(home, configDirName, "agent")
}

// ProjectDir returns the project config dir (.doge).
func ProjectDir(cwd string) string {
	return filepath.Join(cwd, configDirName)
}

// SessionsDir returns the session storage directory.
func SessionsDir() string {
	if v := os.Getenv("DOGE_CODING_AGENT_SESSION_DIR"); v != "" {
		return v
	}
	return filepath.Join(AgentDir(), "sessions")
}

// AuthFile returns the credential store path.
func AuthFile() string {
	return filepath.Join(AgentDir(), "auth.json")
}

// SettingsFile returns the global settings path.
func SettingsFile() string {
	return filepath.Join(AgentDir(), "settings.json")
}

// ProjectSettingsFile returns the project settings path.
func ProjectSettingsFile(cwd string) string {
	return filepath.Join(ProjectDir(cwd), "settings.json")
}

// LogDir returns the diagnostic log directory (logx sink).
func LogDir() string {
	return filepath.Join(AgentDir(), "logs")
}

// LogFile returns the process log path.
func LogFile() string {
	return filepath.Join(LogDir(), "doge.log")
}

// UploadsDir returns the upload staging directory.
func UploadsDir() string {
	return filepath.Join(AgentDir(), "uploads")
}

// AutomationsFile 定时任务定义与调度状态文件（定义+状态合一，可手工编辑）
func AutomationsFile() string {
	return filepath.Join(AgentDir(), "automations.json")
}

// AutomationsDir 定时任务运行台账目录（runs.jsonl 所在）
func AutomationsDir() string {
	return filepath.Join(AgentDir(), "automations")
}

// ModelsFile returns the user models catalog path.
func ModelsFile() string {
	return filepath.Join(AgentDir(), "models.json")
}

// SkillsDirs returns the skill discovery directories (user, project).
func SkillsDirs(cwd string) []string {
	return []string{
		filepath.Join(AgentDir(), "skills"),
		filepath.Join(ProjectDir(cwd), "skills"),
	}
}

// PromptTemplateDirs returns the prompt template directories.
func PromptTemplateDirs(cwd string) []string {
	return []string{
		filepath.Join(AgentDir(), "prompts"),
		filepath.Join(ProjectDir(cwd), "prompts"),
	}
}

// GlobalContextFile returns the global instructions file path (AGENTS.md
// convention, the global layer above the project's AGENTS.md/CLAUDE.md).
func GlobalContextFile() string {
	return filepath.Join(AgentDir(), "AGENTS.md")
}

// EnsureAgentDir creates the agent directory tree.
func EnsureAgentDir() error {
	for _, d := range []string{
		AgentDir(),
		SessionsDir(),
		UploadsDir(),
		AutomationsDir(),
		filepath.Join(AgentDir(), "skills"),
		filepath.Join(AgentDir(), "prompts"),
		LogDir(),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	return nil
}

// Layout 返回 doge 的默认路径布局（注入 harness 会话）。
func Layout() harness.Paths {
	return harness.Paths{
		AgentDir:          AgentDir(),
		ProjectDir:        configDirName,
		SessionsDir:       SessionsDir(),
		UploadsDir:        UploadsDir(),
		ModelsFile:        ModelsFile(),
		GlobalContextFile: GlobalContextFile(),
	}
}

// Identity 返回 doge 的产品身份（默认提示词与子进程环境变量前缀）。
func Identity() harness.Identity {
	return harness.Identity{Name: "doge", EnvPrefix: "DOGE"}
}
