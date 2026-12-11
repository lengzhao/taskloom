package lark

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lengzhao/taskloom/cap/notify"
)

// countWarns counts the warnings containing msg logged while f runs.
func countWarns(t *testing.T, msg string, f func()) int {
	t.Helper()
	h := &warnCounter{msg: msg}
	old := slog.Default()
	slog.SetDefault(slog.New(h))
	defer slog.SetDefault(old)
	f()
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.n
}

type warnCounter struct {
	mu  sync.Mutex
	msg string
	n   int
}

func (h *warnCounter) Enabled(context.Context, slog.Level) bool { return true }
func (h *warnCounter) Handle(_ context.Context, r slog.Record) error {
	if strings.Contains(r.Message, h.msg) {
		h.mu.Lock()
		h.n++
		h.mu.Unlock()
	}
	return nil
}
func (h *warnCounter) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *warnCounter) WithGroup(string) slog.Handler      { return h }

// A project whose group cannot be created gets phase-one DM cards: no topic,
// no timeline by DM. Other tasks of the project do not try again (or log)
// before the retry is due; then a Sync without any new event creates the
// group, opens the topics and moves the DM card into its topic.
func TestTopicGroupCreateFailureFallsBackToDirect(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "p1", 1)
	e.w.addTask("t2", "p1", 1)
	e.w.ask("t1", "q1", "lark:u1")
	e.f.setFail(func(c feishuCall, _ int) int {
		if c.Op == "create" {
			return 99991672
		}
		return 0
	})
	n := e.notifier(t, true, stubEvents{})
	warns := countWarns(t, "chat create failed", func() {
		mustSync(t, n)
		mustTopic(t, n, "t2")
		mustTopic(t, n, "t1")
	})
	if warns != 1 || len(e.f.ops("create")) != 1 {
		t.Fatalf("%d warnings, %d creates", warns, len(e.f.ops("create")))
	}
	sends := e.f.ops("send")
	dm := e.st.rows["lark:u1/t1"].MessageID
	if len(sends) != 1 || sends[0].Target != "u1" || dm == "" || len(e.f.ops("reply")) != 0 || len(e.st.topics) != 0 {
		t.Fatalf("fallback: sends %+v replies %d topics %v", sends, len(e.f.ops("reply")), e.st.topics)
	}
	e.w.addCommit("t1", "comment", "progress")
	e.clock = e.clock.Add(59 * time.Second)
	mustSync(t, n)
	if len(e.f.ops("create")) != 1 || len(e.f.ops("send")) != 1 {
		t.Fatalf("retried early or mirrored by DM: %d creates %d sends", len(e.f.ops("create")), len(e.f.ops("send")))
	}
	e.f.setFail(nil)
	e.clock = e.clock.Add(time.Second)
	mustSync(t, n) // no new event
	if len(e.f.ops("create")) != 2 || e.st.chats["p1"].ChatID == "" {
		t.Fatalf("group not retried: %d creates", len(e.f.ops("create")))
	}
	if e.st.topics["t1"].RootMessageID == "" || e.st.topics["t2"].RootMessageID == "" {
		t.Fatalf("topics not opened: %v", e.st.topics)
	}
	ups := e.f.ops("update")
	if len(ups) != 1 || ups[0].Target != dm {
		t.Fatalf("DM card not moved: %+v", ups)
	}
	if got := e.st.rows["lark:u1/t1"].MessageID; got == dm || got == "" {
		t.Fatal("record still names", got)
	}
	mustSync(t, n)
	if len(e.f.ops("create")) != 2 {
		t.Fatal("retried after success")
	}
}

// A lasting refusal is retried 1 minute after the first attempt, then after
// a wait doubling up to 30 minutes.
func TestTopicGroupRetrySpacing(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "p1", 1)
	e.f.setFail(func(c feishuCall, _ int) int {
		if c.Op == "create" {
			return 99991672
		}
		return 0
	})
	n := e.notifier(t, true, stubEvents{})
	start := e.clock
	var at []time.Duration
	for e.clock.Sub(start) <= 100*time.Minute {
		before := len(e.f.ops("create"))
		mustSync(t, n)
		if len(e.f.ops("create")) > before {
			at = append(at, e.clock.Sub(start))
		}
		e.clock = e.clock.Add(10 * time.Second)
	}
	var gaps []time.Duration
	for i := 1; i < len(at); i++ {
		gaps = append(gaps, at[i]-at[i-1])
	}
	want := []time.Duration{1, 2, 4, 8, 16, 30, 30}
	for i := range want {
		want[i] *= time.Minute
	}
	if fmt.Sprint(gaps) != fmt.Sprint(want) {
		t.Fatalf("retry gaps %v, want %v", gaps, want)
	}
}

// After a restart the need is found again from the delivery records: a
// project task with a card but no topic, in a project without a group, gets
// its group retried on the first Sync without any new event.
func TestTopicGroupRetryAfterRestart(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "p1", 1)
	e.w.ask("t1", "q1", "lark:u1")
	e.f.setFail(func(c feishuCall, _ int) int {
		if c.Op == "create" {
			return 99991672
		}
		return 0
	})
	mustSync(t, e.notifier(t, true, stubEvents{}))
	dm := e.st.rows["lark:u1/t1"].MessageID
	if dm == "" || len(e.st.chats) != 0 {
		t.Fatalf("setup: dm %q chats %v", dm, e.st.chats)
	}
	e.f.setFail(nil)
	mustSync(t, e.notifier(t, true, stubEvents{})) // restarted; cursor at 5: no events
	if len(e.f.ops("create")) != 2 || e.st.topics["t1"].RootMessageID == "" {
		t.Fatalf("not retried after restart: %d creates, topics %v", len(e.f.ops("create")), e.st.topics)
	}
	if ups := e.f.ops("update"); len(ups) != 1 || ups[0].Target != dm {
		t.Fatalf("DM card not moved: %+v", ups)
	}
}

// A wait recorded as known but not pushed (the baseline's backlog) is no
// sign of a failed group: a restart does not create the group for it.
func TestTopicGroupRetryNotSeededByUnpushedWait(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "p1", 1)
	e.w.ask("t1", "q1", "lark:u1")
	e.st.rows["lark:u1/t1"] = notify.Delivery{Tenant: "t", Subject: "lark:u1", TaskID: "t1", Role: "addressee", Object: "q1"}
	e.st.cursor = 5 // no events
	mustSync(t, e.notifier(t, true, stubEvents{}))
	if len(e.f.calls) != 0 {
		t.Fatalf("calls %+v", e.f.calls)
	}
}
