package harness

import "github.com/Cheivin/doge-agent/lib/session"

// 会话分类与元数据键：业务语义归 harness，底层 session 包只存通用 Kind/Meta。
const (
	// SessionKindRemote 标记为远程 mesh 任务 fork 的会话。
	SessionKindRemote = "remote"
	// SessionKindAutomation 标记为定时任务 fork 的会话。
	SessionKindAutomation = "automation"

	// MetaSourceName 记录派发来源的显示名（消息卡片用它替代裸 USER）。
	MetaSourceName = "sourceName"
	// MetaSourcePeerID 记录派发来源的 peer id（任务会话归属校验用）。
	MetaSourcePeerID = "sourcePeerId"
)

// SetSessionSource 把派发来源写入会话头 Meta（对应键为空则跳过）。
func SetSessionSource(s *session.Session, name, peerID string) {
	if s == nil {
		return
	}
	if s.Header.Meta == nil {
		s.Header.Meta = map[string]string{}
	}
	if name != "" {
		s.Header.Meta[MetaSourceName] = name
	}
	if peerID != "" {
		s.Header.Meta[MetaSourcePeerID] = peerID
	}
}

// SessionSource 从元数据字典读派发来源（未设置返回空串）。
func SessionSource(meta map[string]string) (name, peerID string) {
	return meta[MetaSourceName], meta[MetaSourcePeerID]
}
