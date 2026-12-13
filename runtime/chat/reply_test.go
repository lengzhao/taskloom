package chat

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/notify"
	"github.com/lengzhao/taskloom/cap/question"
	"github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/cap/taskview"
)

// store keeps topics, deliveries and origins; other methods are not used.
type store struct {
	notify.Store
	mu         sync.Mutex
	topics     map[string]string // root message -> task
	deliveries []notify.Delivery
	origins    map[string]notify.ChatOrigin
	saveErr    error
}

func (s *store) TaskTopicByRoot(_ context.Context, _, root string) (notify.TaskTopic, error) {
	if id, ok := s.topics[root]; ok {
		return notify.TaskTopic{TaskID: id, RootMessageID: root}, nil
	}
	return notify.TaskTopic{}, fault.ErrNotFound
}
func (s *store) Delivery(_ context.Context, _, subject, taskID string) (notify.Delivery, error) {
	for _, d := range s.deliveries {
		if d.Subject == subject && d.TaskID == taskID {
			return d, nil
		}
	}
	return notify.Delivery{}, fault.ErrNotFound
}
func (s *store) DeliveryByMessage(_ context.Context, _, messageID string) (notify.Delivery, error) {
	for _, d := range s.deliveries {
		if d.MessageID == messageID {
			return d, nil
		}
	}
	return notify.Delivery{}, fault.ErrNotFound
}
func (s *store) SaveChatOrigin(_ context.Context, o notify.ChatOrigin) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.saveErr != nil {
		return s.saveErr
	}
	if s.origins == nil {
		s.origins = map[string]notify.ChatOrigin{}
	}
	s.origins[o.TaskID+"/"+o.CommitID] = o
	return nil
}
func (s *store) ChatOriginByMessage(_ context.Context, tenant, taskID, channel, messageID string) (notify.ChatOrigin, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, o := range s.origins {
		if o.Tenant == tenant && o.TaskID == taskID && o.Channel == channel && o.MessageID == messageID {
			return o, nil
		}
	}
	return notify.ChatOrigin{}, fault.ErrNotFound
}

func (s *store) ChatOrigin(_ context.Context, _, taskID, commitID string) (notify.ChatOrigin, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if o, ok := s.origins[taskID+"/"+commitID]; ok {
		return o, nil
	}
	return notify.ChatOrigin{}, fault.ErrNotFound
}

type voucher struct{ members map[string]bool }

func (v voucher) Vouch(_ context.Context, _, subject, _ string) (string, func(), error) {
	if !v.members[subject] {
		return "", nil, fault.ErrNotFound
	}
	return "tok:" + subject, func() {}, nil
}

// queries returns the open questions of the task, the same to every reader.
type queries struct {
	taskview.Queries
	open []taskview.OpenQuestion
}

func (q queries) Read(context.Context, string, string, taskview.TimelineFilter) (taskview.View, error) {
	return taskview.View{Questions: q.open}, nil
}

// writes records the commands run and appends their commits.
type writes struct {
	question.Commands
	commit.Reader
	mu       sync.Mutex
	keys     []string
	comments []string
	answers  []question.Answer
	commits  []commit.Commit
	err      error
	// during runs inside a write, after its commit exists.
	during func()
}

func (w *writes) Comment(_ context.Context, token, key string, c taskcommand.Comment) (taskcommand.Ref, error) {
	if w.err != nil {
		return taskcommand.Ref{}, w.err
	}
	w.mu.Lock()
	w.keys, w.comments = append(w.keys, key), append(w.comments, token+"|"+c.Body)
	id := "c" + string(rune('0'+len(w.commits)))
	w.commits = append(w.commits, commit.Commit{ID: id, Kind: "comment", Body: c.Body, Author: strings.TrimPrefix(token, "tok:")})
	w.mu.Unlock()
	if w.during != nil {
		w.during()
	}
	return taskcommand.Ref{TaskID: c.TaskID, CommitID: id}, nil
}
func (w *writes) Answer(_ context.Context, token, key string, a question.Answer) (flow.Ref, error) {
	if w.err != nil {
		return flow.Ref{}, w.err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.keys, w.answers = append(w.keys, key), append(w.answers, a)
	w.commits = append(w.commits, commit.Commit{ID: "a-" + a.QuestionID, Kind: "answer", RefID: "qc-" + a.QuestionID, Body: a.Body, Author: strings.TrimPrefix(token, "tok:")})
	return flow.Ref{TaskID: a.TaskID}, nil
}
func (w *writes) Get(_ context.Context, _, _, id string) (commit.Commit, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, c := range w.commits {
		if c.ID == id {
			return c, nil
		}
	}
	return commit.Commit{}, fault.ErrNotFound
}

func (w *writes) Before(context.Context, string, string, int64, int) ([]commit.Commit, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]commit.Commit(nil), w.commits...), nil
}

type port struct {
	acks    []string
	notices []string
}

func (p *port) Ack(_ context.Context, in Inbound) error {
	p.acks = append(p.acks, in.MessageID)
	return nil
}
func (p *port) Notice(_ context.Context, _ Inbound, text string) error {
	p.notices = append(p.notices, text)
	return nil
}

func open(id, addressee string) taskview.OpenQuestion {
	return taskview.OpenQuestion{Question: question.Question{ID: id, CommitID: "qc-" + id, Addressee: addressee}}
}

type fixture struct {
	h *Handler
	s *store
	w *writes
	p *port
}

func newFixture(replies string, open ...taskview.OpenQuestion) fixture {
	s := &store{topics: map[string]string{"om_root": "t1"}}
	w := &writes{}
	p := &port{}
	h := &Handler{Channel: "lark", Tenant: "tn", Provider: "lark", Via: "lark", Replies: replies, Port: p,
		D: Deps{Store: s, Vouch: voucher{members: map[string]bool{"lark:u1": true, "lark:u2": true}},
			Questions: w, Comments: w, Commits: w, Queries: queries{open: open}},
		Log: func(string, ...any) {}}
	return fixture{h, s, w, p}
}

func topicReply(text string) Inbound {
	return Inbound{MessageID: "om_1", Sender: "u1", RootID: "om_root", ParentID: "om_root", Text: text, Kind: KindText}
}

func TestReplyComment(t *testing.T) {
	f := newFixture(RepliesAll)
	f.h.Reply(context.Background(), topicReply("换个思路"))
	if len(f.w.comments) != 1 || f.w.comments[0] != "tok:lark:u1|换个思路" || f.w.keys[0] != "lark:msg:om_1" {
		t.Fatalf("comments = %v keys = %v", f.w.comments, f.w.keys)
	}
	if len(f.p.acks) != 1 || len(f.p.notices) != 0 {
		t.Fatalf("acks = %v notices = %v", f.p.acks, f.p.notices)
	}
	if fromChat, err := f.h.FromChat(context.Background(), "t1", "c0"); err != nil || !fromChat {
		t.Fatalf("FromChat = %v, %v", fromChat, err)
	}
	if fromChat, _ := f.h.FromChat(context.Background(), "t1", "other"); fromChat {
		t.Fatal("an unrecorded commit is from chat")
	}
}

func TestReplyIgnored(t *testing.T) {
	for name, tc := range map[string]struct {
		replies string
		in      Inbound
	}{
		"off":             {RepliesOff, topicReply("x")},
		"bot":             {RepliesAll, func() Inbound { in := topicReply("x"); in.SenderBot = true; return in }()},
		"mention missing": {RepliesMention, topicReply("x")},
		"not in a topic":  {RepliesAll, Inbound{MessageID: "om_1", Sender: "u1", Text: "x", Kind: KindText}},
		"other topic":     {RepliesAll, func() Inbound { in := topicReply("x"); in.RootID = "om_other"; return in }()},
		"only the @":      {RepliesMention, func() Inbound { in := topicReply(""); in.Mentioned = true; return in }()},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(tc.replies)
			f.h.Reply(context.Background(), tc.in)
			if len(f.w.keys) != 0 || len(f.p.acks) != 0 || len(f.p.notices) != 0 {
				t.Fatalf("writes = %v acks = %v notices = %v", f.w.keys, f.p.acks, f.p.notices)
			}
		})
	}
	f := newFixture(RepliesMention)
	in := topicReply("记一下")
	in.Mentioned = true
	f.h.Reply(context.Background(), in)
	if len(f.w.comments) != 1 {
		t.Fatalf("mentioned reply not written: %v", f.w.comments)
	}
}

func TestReplyAnswers(t *testing.T) {
	ctx := context.Background()
	// The only question open to the sender: a plain reply answers it.
	f := newFixture(RepliesAll, open("q1", "lark:u1"), open("q2", "lark:u2"))
	f.h.Reply(ctx, topicReply("按周"))
	if len(f.w.answers) != 1 || f.w.answers[0].QuestionID != "q1" || f.w.answers[0].Body != "按周" || len(f.w.comments) != 0 {
		t.Fatalf("answers = %+v comments = %v", f.w.answers, f.w.comments)
	}
	if len(f.p.notices) != 1 || f.p.notices[0] != NoticeAnswered || len(f.p.acks) != 1 {
		t.Fatalf("notices = %v acks = %v", f.p.notices, f.p.acks)
	}
	if ok, _ := f.h.FromChat(ctx, "t1", "a-q1"); !ok {
		t.Fatal("answer origin not recorded")
	}

	// Two open to the sender: a plain reply is a comment.
	f = newFixture(RepliesAll, open("q1", "lark:u1"), open("q3", "lark:u1"))
	f.h.Reply(ctx, topicReply("嗯"))
	if len(f.w.answers) != 0 || len(f.w.comments) != 1 {
		t.Fatalf("two open: answers = %+v comments = %v", f.w.answers, f.w.comments)
	}

	// Quoting the sender's own question card answers that question.
	f = newFixture(RepliesAll, open("q1", "lark:u1"), open("q3", "lark:u1"))
	f.s.deliveries = []notify.Delivery{{Subject: "lark:u1", TaskID: "t1", Role: "addressee", Object: "q3", MessageID: "om_card"}}
	in := topicReply("CSV")
	in.ParentID = "om_card"
	f.h.Reply(ctx, in)
	if len(f.w.answers) != 1 || f.w.answers[0].QuestionID != "q3" {
		t.Fatalf("quoted card: answers = %+v", f.w.answers)
	}

	// Quoting someone else's card, or another message, is only a comment.
	f = newFixture(RepliesAll, open("q1", "lark:u1"), open("q2", "lark:u2"))
	f.s.deliveries = []notify.Delivery{{Subject: "lark:u2", TaskID: "t1", Role: "addressee", Object: "q2", MessageID: "om_card2"}}
	in = topicReply("我觉得按周")
	in.ParentID = "om_card2"
	f.h.Reply(ctx, in)
	if len(f.w.answers) != 0 || len(f.w.comments) != 1 {
		t.Fatalf("other's card: answers = %+v comments = %v", f.w.answers, f.w.comments)
	}
}

func TestReplyDirect(t *testing.T) {
	ctx := context.Background()
	f := newFixture(RepliesMention, open("q1", "lark:u1"))
	f.s.deliveries = []notify.Delivery{{Subject: "lark:u1", TaskID: "t9", Role: "addressee", Object: "q1", MessageID: "om_card"}}
	// Unquoted: told to quote.
	f.h.Reply(ctx, Inbound{MessageID: "om_d1", Sender: "u1", Direct: true, Text: "好", Kind: KindText})
	if len(f.w.keys) != 0 || len(f.p.notices) != 1 || f.p.notices[0] != NoticeQuote {
		t.Fatalf("unquoted: writes = %v notices = %v", f.w.keys, f.p.notices)
	}
	// Quoting the card answers on its task, mention mode or not.
	f.h.Reply(ctx, Inbound{MessageID: "om_d2", Sender: "u1", Direct: true, ParentID: "om_card", Text: "好", Kind: KindText})
	if len(f.w.answers) != 1 || f.w.answers[0].TaskID != "t9" || f.w.answers[0].QuestionID != "q1" {
		t.Fatalf("quoted: answers = %+v", f.w.answers)
	}
	// Someone else's card (not possible in their own chat, but never trusted).
	f.h.Reply(ctx, Inbound{MessageID: "om_d3", Sender: "u2", Direct: true, ParentID: "om_card", Text: "好", Kind: KindText})
	if len(f.w.keys) != 1 || f.p.notices[len(f.p.notices)-1] != NoticeQuote {
		t.Fatalf("other's card: writes = %v notices = %v", f.w.keys, f.p.notices)
	}
}

func TestReplyNotices(t *testing.T) {
	ctx := context.Background()
	f := newFixture(RepliesAll)
	in := topicReply("")
	in.Kind = KindImage
	f.h.Reply(ctx, in)
	in = topicReply("你好")
	in.Sender = "stranger"
	f.h.Reply(ctx, in)
	f.w.err = az.ErrForbidden
	f.h.Reply(ctx, topicReply("你好"))
	f.w.err = fault.Conflict("task_inactive")
	f.h.Reply(ctx, topicReply("你好"))
	f.w.err = errors.New("db down")
	f.h.Reply(ctx, topicReply("你好"))
	want := []string{NoticeFile, NoticeNotMember, noticePrefix + ToastForbidden, noticePrefix + ToastChanged, NoticeFailed}
	if len(f.p.notices) != len(want) {
		t.Fatalf("notices = %v", f.p.notices)
	}
	for i := range want {
		if f.p.notices[i] != want[i] {
			t.Fatalf("notice %d = %q, want %q", i, f.p.notices[i], want[i])
		}
	}
	if len(f.p.acks) != 0 {
		t.Fatalf("acks = %v", f.p.acks)
	}
}

func TestReplyOriginSaveFails(t *testing.T) {
	f := newFixture(RepliesAll)
	f.s.saveErr = errors.New("db down")
	f.h.Reply(context.Background(), topicReply("x"))
	// The comment holds and is acknowledged; the mirror may echo it once.
	if len(f.w.comments) != 1 || len(f.p.acks) != 1 || len(f.p.notices) != 0 {
		t.Fatalf("comments = %v acks = %v notices = %v", f.w.comments, f.p.acks, f.p.notices)
	}
}

// TestFromChatWaitsForOrigin: the mirror lists a commit that is committed but
// whose origin is not recorded yet; FromChat must wait and see it.
func TestFromChatWaitsForOrigin(t *testing.T) {
	f := newFixture(RepliesAll)
	listed := make(chan struct{})
	got := make(chan bool)
	f.w.during = func() {
		close(listed) // the commit exists: the mirror may list it now
		time.Sleep(20 * time.Millisecond)
	}
	go func() {
		<-listed
		ok, _ := f.h.FromChat(context.Background(), "t1", "c0")
		got <- ok
	}()
	f.h.Reply(context.Background(), topicReply("x"))
	if !<-got {
		t.Fatal("FromChat did not wait for the origin")
	}
}

func TestReplyReplayKeepsCommentAfterQuestionOpens(t *testing.T) {
	ctx := context.Background()
	f := newFixture(RepliesAll)
	in := topicReply("原留言")
	f.h.Reply(ctx, in)
	f.h.D.Queries = queries{open: []taskview.OpenQuestion{open("new", "lark:u1")}}
	f.h.Reply(ctx, in)
	if len(f.w.comments) != 1 || len(f.w.answers) != 0 || len(f.p.acks) != 2 || len(f.p.notices) != 0 {
		t.Fatalf("comments=%v answers=%v acks=%v notices=%v", f.w.comments, f.w.answers, f.p.acks, f.p.notices)
	}
	in.Text = "不同内容"
	f.h.Reply(ctx, in)
	if len(f.w.keys) != 1 || len(f.p.acks) != 2 || len(f.p.notices) != 1 {
		t.Fatalf("different content was accepted: keys=%v acks=%v notices=%v", f.w.keys, f.p.acks, f.p.notices)
	}
}

func TestReplyExistingReceiptWithoutOriginDoesNotClaimFailure(t *testing.T) {
	f := newFixture(RepliesAll)
	f.w.err = fault.Conflict(fault.CodeIdempotencyKeyReused)
	f.h.Reply(context.Background(), topicReply("可能已提交"))
	if len(f.p.acks) != 0 || len(f.p.notices) != 1 || !strings.Contains(f.p.notices[0], "可能已经记录") {
		t.Fatalf("acks=%v notices=%v", f.p.acks, f.p.notices)
	}
}
