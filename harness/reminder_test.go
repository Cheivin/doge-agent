package harness

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Cheivin/agentkit/loop/ai"
)

// TestBeforeRequestGoalReminder 长跑按间隔复述原始诉求，压缩后强制复述一次，
// 且首轮与无目标时不注入
func TestBeforeRequestGoalReminder(t *testing.T) {
	s := &AgentSession{}
	s.setGoal("修好登录页")

	// 首轮目标就是最新消息，复述纯浪费
	if msgs := s.beforeRequest(nil, 0); msgs != nil {
		t.Fatalf("turn 0 injected %d reminders", len(msgs))
	}
	// 间隔内不注入
	for _, turn := range []int{1, 2, 3, 4} {
		if msgs := s.beforeRequest(nil, turn); msgs != nil {
			t.Fatalf("turn %d injected %d reminders", turn, len(msgs))
		}
	}
	msgs := s.beforeRequest(nil, reminderEveryNTurns-1)
	if len(msgs) != 1 {
		t.Fatalf("turn %d injected %d reminders", reminderEveryNTurns-1, len(msgs))
	}
	text := msgs[0].Text()
	if msgs[0].Role != ai.RoleUser || !strings.Contains(text, "修好登录页") {
		t.Fatalf("reminder = %q", text)
	}
	// 下一个间隔点之前不再注入
	if msgs := s.beforeRequest(nil, reminderEveryNTurns); msgs != nil {
		t.Fatalf("turn %d injected %d reminders", reminderEveryNTurns, len(msgs))
	}

	// 压缩后摘要冲掉了诉求，下个请求必须复述
	s.remindGoal = true
	if msgs := s.beforeRequest(nil, 0); len(msgs) != 1 {
		t.Fatalf("forced reminder injected %d messages", len(msgs))
	}
	// 强制只生效一次
	if msgs := s.beforeRequest(nil, 0); msgs != nil {
		t.Fatalf("forced reminder repeated %d times", len(msgs))
	}

	// 无目标（fork 出的新会话尚未收到消息）不注入
	empty := &AgentSession{}
	if msgs := empty.beforeRequest(nil, reminderEveryNTurns-1); msgs != nil {
		t.Fatalf("empty goal injected %d reminders", len(msgs))
	}
}

// TestTruncateGoal 超长目标按 rune 边界截断，不切出半个多字节字符
func TestTruncateGoal(t *testing.T) {
	if got := truncateGoal("短目标"); got != "短目标" {
		t.Fatalf("short goal = %q", got)
	}

	// 3 字节一个 rune，2000 落在 rune 中间，必须回退到边界
	long := strings.Repeat("目", goalMaxBytes)
	got := truncateGoal(long)
	if !utf8.ValidString(got) {
		t.Fatalf("truncated goal is not valid utf8: %q", got)
	}
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("truncated goal = %q, want an ellipsis tail", got)
	}
	if n := len(got) - len("…"); n > goalMaxBytes {
		t.Fatalf("truncated prefix is %d bytes, want <= %d", n, goalMaxBytes)
	}
	if n := utf8.RuneCountInString(got); n != goalMaxBytes/3+1 {
		t.Fatalf("truncated goal has %d runes, want %d", n, goalMaxBytes/3+1)
	}
}
