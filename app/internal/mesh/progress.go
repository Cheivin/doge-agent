package mesh

// Progress 是一条发往 UI 的远端任务状态更新（不进对话转录）。
type Progress struct {
	TaskID  string `json:"taskId"`
	Peer    string `json:"peer,omitempty"`
	Status  string `json:"status,omitempty"`
	Message string `json:"message,omitempty"`
}
