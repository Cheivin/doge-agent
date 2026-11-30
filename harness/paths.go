package harness

import "path/filepath"

// Paths 定义宿主把配置与数据落在哪里。零值表示不读全局目录——所有内容都
// 由调用方显式注入，库自身不假设任何目录名。
type Paths struct {
	AgentDir          string // 全局配置根（permissions.json、skills/、models.json…）
	ProjectDir        string // 项目配置目录名（如 ".doge"）；空 = 不读项目层
	SessionsDir       string // 空 = AgentDir/sessions
	UploadsDir        string // 空 = AgentDir/uploads
	ModelsFile        string // 空 = AgentDir/models.json
	GlobalContextFile string // 空 = AgentDir/AGENTS.md
}

// projectDir 返回项目配置目录的绝对路径（cwd 下的配置目录名）。
func (p Paths) projectDir(cwd string) string {
	if p.ProjectDir == "" {
		return ""
	}
	return filepath.Join(cwd, p.ProjectDir)
}

// settingsFile 返回全局设置文件路径（"" = 未配置全局目录）。
func (p Paths) settingsFile() string {
	if p.AgentDir == "" {
		return ""
	}
	return filepath.Join(p.AgentDir, "settings.json")
}

// projectSettingsFile 返回项目设置文件路径（"" = 无项目层）。
func (p Paths) projectSettingsFile(cwd string) string {
	d := p.projectDir(cwd)
	if d == "" {
		return ""
	}
	return filepath.Join(d, "settings.json")
}

// modelsFile 返回自定义模型文件路径。
func (p Paths) modelsFile() string {
	if p.ModelsFile != "" {
		return p.ModelsFile
	}
	if p.AgentDir == "" {
		return ""
	}
	return filepath.Join(p.AgentDir, "models.json")
}

// globalContextFile 返回全局指令文件路径。
func (p Paths) globalContextFile() string {
	if p.GlobalContextFile != "" {
		return p.GlobalContextFile
	}
	if p.AgentDir == "" {
		return ""
	}
	return filepath.Join(p.AgentDir, "AGENTS.md")
}

// skillsDirs 返回技能发现目录：全局 + 项目（按序去重由加载器处理）。
func (p Paths) skillsDirs(cwd string) []string {
	var dirs []string
	if p.AgentDir != "" {
		dirs = append(dirs, filepath.Join(p.AgentDir, "skills"))
	}
	if d := p.projectDir(cwd); d != "" {
		dirs = append(dirs, filepath.Join(d, "skills"))
	}
	return dirs
}

// uploadsDir 返回上传暂存目录。
func (p Paths) uploadsDir() string {
	if p.UploadsDir != "" {
		return p.UploadsDir
	}
	if p.AgentDir == "" {
		return ""
	}
	return filepath.Join(p.AgentDir, "uploads")
}
