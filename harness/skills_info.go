package harness

import "github.com/Cheivin/doge-agent/skills"

// SkillsInfo returns the session's loaded skills — the set behind its skill
// tool and <available_skills> block (mirrors the session-level MCP view).
func (s *AgentSession) SkillsInfo() []skills.SkillInfo {
	disabled := DisabledSkillSet(s.paths, s.Cwd)
	// reloadSkills 从 HTTP goroutine 持锁写 s.skills，读取必须走快照
	loaded := s.loadedSkills()
	out := make([]skills.SkillInfo, 0, len(loaded))
	for _, sk := range loaded {
		out = append(out, skills.SkillInfo{
			Name:                   sk.Name,
			Description:            sk.Description,
			Location:               sk.FilePath,
			DisableModelInvocation: sk.DisableModelInvocation,
			ContentLength:          len(sk.Content),
			Disabled:               disabled[sk.Name],
		})
	}
	return out
}
