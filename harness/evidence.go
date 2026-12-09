package harness

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/Cheivin/agentkit/advisor"
	"github.com/Cheivin/agentkit/loop/agent"
	"github.com/Cheivin/agentkit/loop/ai"
	"github.com/Cheivin/agentkit/session"
)

// 证据包：顾问看的是转录，不是工作区。被压缩掉的历史、整文件重写、
// 命令的真实输出在转录里零散甚至缺席，汇总成台账后才是地面真值。
// 台账从会话文件派生——文件是 append-only 且不受压缩影响，所以长任务里
// 早期改动在上下文被摘要掉之后仍然可重建。
const (
	// defaultEvidenceFiles 台账最多列出的文件数
	defaultEvidenceFiles = 20
	// defaultEvidenceDiffBytes 单文件 diff 字节上限
	defaultEvidenceDiffBytes = 4000
	// defaultEvidenceCommands 最近的命令条数
	defaultEvidenceCommands = 5
	// defaultEvidenceOutputBytes 单条命令输出字节上限
	defaultEvidenceOutputBytes = 2000
	// defaultEvidenceBytes 证据包总字节上限
	defaultEvidenceBytes = 24000
	// evidenceScanBuffer 会话文件单行上限（工具结果与图片 base64 可能很大）
	evidenceScanBuffer = 16 << 20
)

type (
	// EvidenceOptions 证据包组装参数；零值取默认
	EvidenceOptions struct {
		MaxFiles       int // 台账最多列出的文件数
		MaxDiffBytes   int // 单文件 diff 字节上限
		MaxCommands    int // 最近的命令条数
		MaxOutputBytes int // 单条命令输出字节上限
		MaxBytes       int // 证据包总字节上限
	}

	// Evidence 从会话记录派生的地面真值
	Evidence struct {
		Files    []FileChange // 改动台账，按最后改动时间倒序
		Commands []CommandRun // 最近命令，按时间正序
		Notes    []string     // 省略标注
	}

	// FileChange 单个文件的改动记录
	FileChange struct {
		Path     string // 文件路径
		Edits    int    // edit 次数
		Rewrites int    // write 整文件重写次数
		Bytes    int    // 最近一次整文件重写的字节数
		Diff     string // 合并后的 diff（已截断）
		LastAt   int64  // 最后改动时间（毫秒）
	}

	// CommandRun 单条命令记录
	CommandRun struct {
		Command string // 命令原文
		Output  string // 输出（已截断）
		IsError bool   // 工具结果是否报错
		At      int64  // 执行时间（毫秒）
	}

	// pendingCall 等待结果配对的工具调用
	pendingCall struct {
		name string
		args map[string]any
		at   int64
	}
)

// withDefaults 补齐零值参数
func (o EvidenceOptions) withDefaults() EvidenceOptions {
	if o.MaxFiles <= 0 {
		o.MaxFiles = defaultEvidenceFiles
	}
	if o.MaxDiffBytes <= 0 {
		o.MaxDiffBytes = defaultEvidenceDiffBytes
	}
	if o.MaxCommands <= 0 {
		o.MaxCommands = defaultEvidenceCommands
	}
	if o.MaxOutputBytes <= 0 {
		o.MaxOutputBytes = defaultEvidenceOutputBytes
	}
	if o.MaxBytes <= 0 {
		o.MaxBytes = defaultEvidenceBytes
	}
	return o
}

// EvidenceMaterial 把证据包接到基础材料之后，返回 advisor 可用的材料函数。
// base 负责转录快照（通常是 advisor.DefaultMaterial），本函数只负责追加
// 宿主侧的地面真值并合并省略标注。读文件失败时降级为只用 base。
func EvidenceMaterial(base advisor.Material, sessionFile string, opts EvidenceOptions) advisor.Material {
	return EvidenceMaterialFunc(base, func() string { return sessionFile }, opts)
}

// EvidenceMaterialFunc 同 EvidenceMaterial，但每次送审时动态取当前会话文件路径，
// 切换会话（/new、/open）后仍指向最新会话文件。
func EvidenceMaterialFunc(base advisor.Material, sessionFile func() string, opts EvidenceOptions) advisor.Material {
	opts = opts.withDefaults()
	return func(ctx context.Context, ac *agent.AgentContext) ([]*ai.Message, []string) {
		var msgs []*ai.Message
		var notes []string
		if base != nil {
			msgs, notes = base(ctx, ac)
		}
		path := ""
		if sessionFile != nil {
			path = sessionFile()
		}
		ev, err := ReadEvidence(path, opts)
		if err != nil {
			return msgs, append(notes, "the change ledger is unavailable: "+err.Error())
		}
		text := ev.Render(opts)
		if text == "" {
			return msgs, append(notes, ev.Notes...)
		}
		out := make([]*ai.Message, 0, len(msgs)+1)
		out = append(out, msgs...)
		out = append(out, &ai.Message{
			Role:    ai.RoleUser,
			Content: []ai.ContentBlock{ai.TextBlock(text)},
		})
		return out, append(notes, ev.Notes...)
	}
}

// ReadEvidence 从会话文件派生证据包。只读磁盘、不碰 Session 内部状态，
// 因此与正在写入的会话无竞态，跨进程（Web 多窗口）也可用。
func ReadEvidence(path string, opts EvidenceOptions) (*Evidence, error) {
	opts = opts.withDefaults()
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var entries []*session.SessionEntry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), evidenceScanBuffer)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var e session.SessionEntry
		// 会话头与写入中的半行解析后不是消息条目，直接跳过
		if err := json.Unmarshal(line, &e); err != nil {
			continue
		}
		if e.Type != session.EntryMessage || e.Message == nil {
			continue
		}
		entries = append(entries, &e)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return buildEvidence(entries, opts), nil
}

// buildEvidence 按时间顺序配对工具调用与结果，汇总成台账
func buildEvidence(entries []*session.SessionEntry, opts EvidenceOptions) *Evidence {
	pending := map[string]pendingCall{}
	files := map[string]*FileChange{}
	var commands []CommandRun

	for _, e := range entries {
		m := e.Message
		switch m.Role {
		case ai.RoleAssistant:
			for _, b := range m.Blocks() {
				if b.Type == ai.ContentTypeToolCall && b.ToolCallID != "" {
					pending[b.ToolCallID] = pendingCall{name: b.ToolName, args: b.Arguments, at: at(m, e)}
				}
			}
		case ai.RoleToolResult:
			call, ok := pending[m.ToolCallID]
			if !ok {
				continue
			}
			delete(pending, m.ToolCallID)
			switch call.name {
			case "write":
				path, _ := call.args["path"].(string)
				content, _ := call.args["content"].(string)
				if path == "" {
					continue
				}
				fc := touchFile(files, path, call.at)
				fc.Rewrites++
				fc.Bytes = len(content)
			case "edit":
				path, _ := call.args["path"].(string)
				if path == "" {
					continue
				}
				fc := touchFile(files, path, call.at)
				fc.Edits++
				if diff := diffOf(m); diff != "" {
					fc.Diff = joinDiff(fc.Diff, diff, opts.MaxDiffBytes)
				}
			case "bash":
				command, _ := call.args["command"].(string)
				if command == "" {
					continue
				}
				commands = append(commands, CommandRun{
					Command: command,
					Output:  truncateBytes(m.Text(), opts.MaxOutputBytes),
					IsError: m.IsError,
					At:      call.at,
				})
			}
		}
	}

	ev := &Evidence{}
	for _, fc := range files {
		ev.Files = append(ev.Files, *fc)
	}
	sort.Slice(ev.Files, func(i, j int) bool { return ev.Files[i].LastAt > ev.Files[j].LastAt })
	if len(ev.Files) > opts.MaxFiles {
		ev.Notes = append(ev.Notes, fmt.Sprintf(
			"the change ledger lists the %d most recently changed files; %d older ones were omitted",
			opts.MaxFiles, len(ev.Files)-opts.MaxFiles))
		ev.Files = ev.Files[:opts.MaxFiles]
	}
	if len(commands) > opts.MaxCommands {
		ev.Notes = append(ev.Notes, fmt.Sprintf(
			"only the %d most recent commands are included; %d earlier ones were omitted",
			opts.MaxCommands, len(commands)-opts.MaxCommands))
		commands = commands[len(commands)-opts.MaxCommands:]
	}
	ev.Commands = commands

	// 只有整文件重写、没有 edit 的文件，台账里只有字节数，顾问看不到内容
	opaque := 0
	for _, fc := range ev.Files {
		if fc.Rewrites > 0 && fc.Edits == 0 {
			opaque++
		}
	}
	if opaque > 0 {
		ev.Notes = append(ev.Notes, fmt.Sprintf(
			"%d file(s) were rewritten whole and have no edit diff, so the ledger shows their size only, not their content", opaque))
	}
	return ev
}

// touchFile 取或建文件记录并刷新最后改动时间
func touchFile(files map[string]*FileChange, path string, at int64) *FileChange {
	fc := files[path]
	if fc == nil {
		fc = &FileChange{Path: path}
		files[path] = fc
	}
	if at > fc.LastAt {
		fc.LastAt = at
	}
	return fc
}

// diffOf 从 edit 工具结果的 Details 里取 diff
func diffOf(m *ai.Message) string {
	details, ok := m.Details.(map[string]any)
	if !ok {
		return ""
	}
	diff, _ := details["diff"].(string)
	return diff
}

// joinDiff 追加一段 diff，超限时截断并标注
func joinDiff(current, next string, limit int) string {
	if current == "" {
		return truncateBytes(next, limit)
	}
	joined := current + "\n" + next
	if len(joined) <= limit {
		return joined
	}
	return truncateBytes(joined, limit)
}

// at 取消息时间戳，缺失时回退到条目时间
func at(m *ai.Message, e *session.SessionEntry) int64 {
	if m.Timestamp > 0 {
		return m.Timestamp
	}
	return e.Timestamp
}

// truncateBytes 按字节截断并标注
func truncateBytes(s string, limit int) string {
	if limit <= 0 || len(s) <= limit {
		return s
	}
	return s[:limit] + "…(truncated)"
}

// Render 渲染证据包文本；无改动且无命令时返回空串
func (e *Evidence) Render(opts EvidenceOptions) string {
	opts = opts.withDefaults()
	if len(e.Files) == 0 && len(e.Commands) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<change_ledger>\n")
	b.WriteString("Derived from the session file, so it also covers history that has been compacted out of the conversation.\n")
	for _, fc := range e.Files {
		b.WriteString("\n" + fc.Path + " — " + describeChange(fc) + "\n")
		if fc.Diff != "" {
			b.WriteString(fc.Diff)
			if !strings.HasSuffix(fc.Diff, "\n") {
				b.WriteString("\n")
			}
		}
	}
	b.WriteString("</change_ledger>\n")

	if len(e.Commands) > 0 {
		b.WriteString("\n<recent_commands>\n")
		for _, c := range e.Commands {
			b.WriteString("$ " + c.Command + "\n")
			if c.IsError {
				b.WriteString("[reported an error]\n")
			}
			if c.Output != "" {
				b.WriteString(c.Output)
				if !strings.HasSuffix(c.Output, "\n") {
					b.WriteString("\n")
				}
			}
			b.WriteString("\n")
		}
		b.WriteString("</recent_commands>\n")
	}

	out := b.String()
	if len(out) > opts.MaxBytes {
		out = out[:opts.MaxBytes] + "\n…(evidence pack truncated)\n"
	}
	return out
}

// describeChange 描述单个文件的改动形态
func describeChange(fc FileChange) string {
	var parts []string
	if fc.Edits > 0 {
		parts = append(parts, fmt.Sprintf("%d edit(s)", fc.Edits))
	}
	if fc.Rewrites > 0 {
		parts = append(parts, fmt.Sprintf("%d whole-file rewrite(s), last one %d bytes", fc.Rewrites, fc.Bytes))
	}
	if len(parts) == 0 {
		return "changed"
	}
	return strings.Join(parts, ", ")
}
