package lark

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lengzhao/taskloom/cap/acceptance"
	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/catalog"
	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/delivery"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/file"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/notify"
	"github.com/lengzhao/taskloom/cap/question"
	"github.com/lengzhao/taskloom/cap/task"
	"github.com/lengzhao/taskloom/cap/taskview"
	"github.com/lengzhao/taskloom/runtime/chat"
)

// The notifier logs every Feishu failure; the tests provoke many on purpose.
func init() { slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil))) }

// feishuCall is one request the fake Feishu received.
type feishuCall struct {
	Op, Target string // Op: create, add, remove, rename, send, reply, update
	Query      string // the raw query string, e.g. receive_id_type=user_id
	Body       map[string]any
}

// fakeFeishu answers the topic endpoints and records every call. fail, when
// set, gives a Feishu error code for a call (0 = success).
type fakeFeishu struct {
	mu    sync.Mutex
	calls []feishuCall
	fail  func(c feishuCall, nth int) int
	n     int
	srv   *httptest.Server
}

func newFakeFeishu(t *testing.T) *fakeFeishu {
	f := &fakeFeishu{}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeFeishu) serve(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/open-apis/")
	if path == "auth/v3/tenant_access_token/internal" {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "x", "expire": 7200})
		return
	}
	if path == "bot/v3/info" {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "bot": map[string]any{"open_id": "ou_bot"}})
		return
	}
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	c := feishuCall{Body: body, Query: r.URL.RawQuery}
	parts := strings.Split(path, "/") // im v1 chats|messages [id] [members|reply]
	switch {
	case parts[2] == "chats" && len(parts) == 3:
		c.Op = "create"
	case parts[2] == "chats" && len(parts) == 5 && r.Method == http.MethodPost:
		c.Op, c.Target = "add", parts[3]
	case parts[2] == "chats" && len(parts) == 5:
		c.Op, c.Target = "remove", parts[3]
	case parts[2] == "chats" && r.Method == http.MethodDelete:
		c.Op, c.Target = "disband", parts[3]
	case parts[2] == "chats":
		c.Op, c.Target = "rename", parts[3]
	case len(parts) == 3:
		c.Op, c.Target = "send", fmt.Sprint(body["receive_id"])
	case len(parts) == 5 && parts[4] == "reactions":
		c.Op, c.Target = "react", parts[3]
	case len(parts) == 5:
		c.Op, c.Target = "reply", parts[3]
	default:
		c.Op, c.Target = "update", parts[3]
	}
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.n++
	nth := f.n
	code := 0
	if f.fail != nil {
		code = f.fail(c, nth)
	}
	f.mu.Unlock()
	if code != 0 {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "msg": "refused"})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"code": 0,
		"data": map[string]any{"chat_id": fmt.Sprintf("oc_%d", nth), "message_id": fmt.Sprintf("om_%d", nth)}})
}

func (f *fakeFeishu) setFail(fn func(c feishuCall, nth int) int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = fn
}

// ops lists the calls of the given kind.
func (f *fakeFeishu) ops(op string) []feishuCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []feishuCall
	for _, c := range f.calls {
		if c.Op == op {
			out = append(out, c)
		}
	}
	return out
}

// replyLines are the text of each reply, in order.
func (f *fakeFeishu) replyLines() []string {
	var out []string
	for _, c := range f.ops("reply") {
		out = append(out, fmt.Sprint(c.Body["content"]))
	}
	return out
}

// world is the task facts the topic stubs read.
type world struct {
	tasks    map[string]task.Task
	phase    map[string]flow.Phase
	parent   map[string]string
	commits  map[string][]commit.Commit
	projects map[string]catalog.Project
	// questions are each task's open questions, asked by the owner.
	questions map[string][]taskview.OpenQuestion
	files     map[string]string            // file ID -> name
	answered  map[string]question.Question // by question ID
	// tweak, when set for a task, adjusts every view read of it.
	tweak map[string]func(v *taskview.View)
	seq   int64
}

func newWorld() *world {
	return &world{tasks: map[string]task.Task{}, phase: map[string]flow.Phase{}, parent: map[string]string{},
		commits: map[string][]commit.Commit{}, questions: map[string][]taskview.OpenQuestion{}, answered: map[string]question.Question{}, tweak: map[string]func(*taskview.View){}, projects: map[string]catalog.Project{
			"p1": {ID: "p1", Name: "P1", Owner: "lark:owner", Members: []string{"lark:u1", "agent:a1", "admin"}},
		}}
}

func (w *world) addTask(id, project string, commits int) {
	w.tasks[id] = task.Task{ID: id, Title: "title " + id, Owner: "lark:owner", ProjectID: project}
	w.phase[id] = flow.PhaseActive
	for range commits {
		w.addCommit(id, "comment", "step")
	}
}

func (w *world) addCommit(taskID, kind, body string) {
	w.seq++
	w.commits[taskID] = append(w.commits[taskID], commit.Commit{TaskID: taskID, ID: fmt.Sprint("c", w.seq),
		Author: "lark:u1", Kind: kind, Body: fmt.Sprint(body, " ", w.seq), Sequence: w.seq, CreatedAt: time.Unix(w.seq, 0)})
}

// ask has the owner ask addressee a question on the task: a question commit
// and an open question the addressee now waits on.
func (w *world) ask(taskID, questionID, addressee string) {
	w.addCommit(taskID, "question", "能否确认")
	cs := w.commits[taskID]
	cs[len(cs)-1].Author = "lark:owner"
	w.questions[taskID] = append(w.questions[taskID], taskview.OpenQuestion{
		Question: question.Question{TaskID: taskID, ID: questionID, Addressee: addressee, CommitID: cs[len(cs)-1].ID},
		Asker:    "lark:owner", Body: "能否确认"})
}

type worldTasks struct{ w *world }

func (s worldTasks) GetTask(_ context.Context, _, id string) (task.Task, error) {
	t, ok := s.w.tasks[id]
	if !ok {
		return t, fault.ErrNotFound
	}
	return t, nil
}
func (worldTasks) AssignedBy(context.Context, string, string) (string, error) { return "", nil }
func (worldTasks) InvitedBy(context.Context, az.Participant) (string, error)  { return "", nil }

// GetQuestion finds an open question, or one answered through world.answer.
func (s worldTasks) GetQuestion(_ context.Context, _, taskID, id string) (question.Question, error) {
	for _, q := range s.w.questions[taskID] {
		if q.ID == id {
			return q.Question, nil
		}
	}
	if q, ok := s.w.answered[id]; ok {
		return q, nil
	}
	return question.Question{}, fault.ErrNotFound
}

func (s worldTasks) Get(_ context.Context, _, taskID, id string) (commit.Commit, error) {
	for _, c := range s.w.commits[taskID] {
		if c.ID == id {
			return c, nil
		}
	}
	return commit.Commit{}, fault.ErrNotFound
}

// answer has addressee answer the open question: an answer commit, and the
// question no longer open.
func (w *world) answer(taskID, questionID, body string) {
	qs := w.questions[taskID]
	for i, q := range qs {
		if q.ID != questionID {
			continue
		}
		w.addCommit(taskID, "answer", body)
		cs := w.commits[taskID]
		a := &cs[len(cs)-1]
		a.Author, a.Body, a.RefID = q.Addressee, body, q.CommitID
		q.Question.AnswerCommitID = a.ID
		w.answered[questionID] = q.Question
		w.questions[taskID] = append(qs[:i:i], qs[i+1:]...)
		return
	}
}

type worldQueries struct {
	taskview.Queries
	w *world
}

func (q worldQueries) Read(_ context.Context, token, id string, _ taskview.TimelineFilter) (taskview.View, error) {
	t, ok := q.w.tasks[id]
	if !ok {
		return taskview.View{}, fault.ErrNotFound
	}
	v := taskview.View{Task: t}
	v.Viewer = strings.TrimPrefix(token, "tok:")
	v.Position = flow.Position{Status: q.w.phase[id]}
	v.Assignee = "lark:u1"
	if p := q.w.parent[id]; p != "" {
		v.Parent = &taskview.PlanTask{TaskID: p, Title: q.w.tasks[p].Title}
	}
	if cs := q.w.commits[id]; len(cs) > 0 {
		v.Commits = cs[len(cs)-1:]
	}
	if qs := q.w.questions[id]; len(qs) > 0 {
		v.Questions, v.NextActor = qs, taskview.ActorAddressee
		for _, oq := range qs {
			v.Participants = append(v.Participants, oq.Addressee)
			v.ForMe = v.ForMe || oq.Addressee == v.Viewer
		}
	}
	if f := q.w.tweak[id]; f != nil {
		f(&v)
	}
	return v, nil
}
func (worldQueries) List(context.Context, string, taskview.ListFilter) ([]taskview.Summary, string, error) {
	return nil, "", nil
}

type worldProjects struct{ w *world }

func (s worldProjects) GetProject(_ context.Context, _, id string) (catalog.Project, error) {
	p, ok := s.w.projects[id]
	if !ok {
		return p, fault.ErrNotFound
	}
	return p, nil
}

type worldCommits struct {
	commit.Reader
	w *world
}

func (s worldCommits) List(_ context.Context, _, taskID string, after int64, limit int) ([]commit.Commit, error) {
	var out []commit.Commit
	for _, c := range s.w.commits[taskID] {
		if c.Sequence > after && len(out) < limit {
			out = append(out, c)
		}
	}
	return out, nil
}
func (s worldCommits) Last(_ context.Context, _, taskID string) (commit.Commit, error) {
	cs := s.w.commits[taskID]
	if len(cs) == 0 {
		return commit.Commit{}, fault.ErrNotFound
	}
	return cs[len(cs)-1], nil
}

// namedMembers lists the active members with names; a subject in inactive
// is left out (deactivated), and extra adds more active subjects.
// worldFiles names every file ID of the world's files; any other ID is
// unknown.
type worldFiles struct{ w *world }

func (s worldFiles) ListFiles(_ context.Context, _, taskID, _ string) ([]file.File, error) {
	var out []file.File
	for id, name := range s.w.files {
		out = append(out, file.File{TaskID: taskID, ID: id, Name: name})
	}
	return out, nil
}

type namedMembers struct {
	stubMembers
	inactive map[string]bool
	extra    []string
}

func (m namedMembers) ListActiveMembers(_ context.Context, _ string, q az.MemberQuery) ([]az.MemberOption, error) {
	if q.Kind != "" {
		return nil, nil
	}
	var out []az.MemberOption
	for _, o := range []az.MemberOption{{Subject: "lark:owner", Name: "老板"}, {Subject: "lark:u1", Name: "小明"},
		{Subject: "lark:u2"}, {Subject: "lark:x1", Name: "小红"}, {Subject: "agent:a1", Name: "助手", Kind: "agent"}} {
		if !m.inactive[o.Subject] {
			out = append(out, o)
		}
	}
	for i := range 120 {
		out = append(out, az.MemberOption{Subject: fmt.Sprintf("lark:m%03d", i)})
	}
	for _, s := range m.extra {
		out = append(out, az.MemberOption{Subject: s})
	}
	return out, nil
}

type topicEnv struct {
	// inactive are the deactivated members (see namedMembers).
	inactive map[string]bool
	f        *fakeFeishu
	w        *world
	st       *memStore
	sleep    []time.Duration
	clock    time.Time
	// idType is the configured Feishu ID type ("" = default user_id);
	// questions, when set, replaces nopQuestion.
	idType    string
	questions question.Commands
	// extra are more active members (see namedMembers).
	extra []string
	// replies is the configured reply mode ("" = off); comments, when set,
	// is the comment command.
	replies  string
	comments chat.Commenter
}

func newTopicEnv(t *testing.T) *topicEnv {
	return &topicEnv{inactive: map[string]bool{}, f: newFakeFeishu(t), w: newWorld(), st: &memStore{rows: map[string]notify.Delivery{}}, clock: time.Unix(1_000_000, 0)}
}

// notifier builds a Notifier over the env; ev nil serves no events.
func (e *topicEnv) notifier(t *testing.T, topics bool, ev stubEvents) *Notifier {
	t.Helper()
	var qs question.Commands = nopQuestion{}
	if e.questions != nil {
		qs = e.questions
	}
	n, err := New(Config{Tenant: "t", Provider: "lark", AppID: "a", AppSecret: "s", EncryptKey: "k",
		APIBase: e.f.srv.URL, AppURL: "http://127.0.0.1:8080/", Topics: topics, IDType: e.idType, Replies: e.replies},
		Deps{Events: ev, Vouch: stubVouch{}, Members: namedMembers{inactive: e.inactive, extra: e.extra}, Tasks: worldTasks{e.w},
			Queries: worldQueries{w: e.w}, Store: e.st, Executions: nopExec{}, Reviews: nopReview{}, Questions: qs,
			Projects: worldProjects{e.w}, Commits: worldCommits{w: e.w}, Files: worldFiles{e.w}, Comments: e.comments})
	if err != nil {
		t.Fatal(err)
	}
	n.now = func() time.Time { return e.clock }
	n.sleep = func(_ context.Context, d time.Duration) error { e.sleep = append(e.sleep, d); return nil }
	return n
}

func mustTopic(t *testing.T, n *Notifier, id string) {
	t.Helper()
	if err := n.topic(context.Background(), id); err != nil {
		t.Fatal(err)
	}
}

func TestTopicCreatesGroupOncePerProject(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "p1", 0)
	e.w.addTask("t2", "p1", 0)
	e.w.addTask("t3", "", 0) // outside any project: no topic
	n := e.notifier(t, true, stubEvents{})
	for _, id := range []string{"t1", "t2", "t3"} {
		mustTopic(t, n, id)
	}
	creates := e.f.ops("create")
	if len(creates) != 1 {
		t.Fatalf("createChat called %d times", len(creates))
	}
	if got := fmt.Sprint(creates[0].Body["user_id_list"]); got != "[owner u1]" {
		t.Fatalf("group members %s", got)
	}
	if c := e.st.chats["p1"]; !reflect.DeepEqual(c.Members, []string{"lark:owner", "lark:u1"}) || c.Name != "[TL] P1" {
		t.Fatalf("saved chat %+v", c)
	}
	if sends := e.f.ops("send"); len(sends) != 2 || sends[0].Target != "oc_1" {
		t.Fatalf("root cards %+v", sends)
	}
	if _, ok := e.st.topics["t3"]; ok {
		t.Fatal("task outside a project got a topic")
	}
}

func TestTopicBaselineNoReplay(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "p1", 5)
	e.w.addTask("t2", "p1", 2)
	e.w.phase["t2"] = flow.PhaseCompleted
	n := e.notifier(t, true, stubEvents{})
	mustTopic(t, n, "t1")
	mustTopic(t, n, "t2")
	tp := e.st.topics["t1"]
	if tp.Mirrored != 5 || tp.RootMessageID == "" || tp.Status != "小明 处理中" {
		t.Fatalf("topic %+v", tp)
	}
	sends := e.f.ops("send")
	if len(sends) != 1 || len(e.f.ops("reply")) != 0 {
		t.Fatalf("sends %d replies %d", len(sends), len(e.f.ops("reply")))
	}
	card := fmt.Sprint(sends[0].Body["content"])
	for _, want := range []string{"[小明 处理中] title t1", `\u003cat id=owner\u003e`, "小明（留言）：step 5"} {
		if !strings.Contains(card, want) {
			t.Fatalf("root card lacks %q: %s", want, card)
		}
	}
	if _, ok := e.st.topics["t2"]; ok {
		t.Fatal("completed task got a topic")
	}
}

func TestTopicMirrorsEachCommitInOrder(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "p1", 5)
	n := e.notifier(t, true, stubEvents{})
	mustTopic(t, n, "t1")
	root := e.st.topics["t1"].RootMessageID
	for range 3 {
		e.w.addCommit("t1", "comment", "more")
	}
	mustTopic(t, n, "t1")
	replies := e.f.ops("reply")
	if len(replies) != 3 {
		t.Fatalf("%d replies", len(replies))
	}
	for i, r := range replies {
		if r.Target != root || !strings.Contains(fmt.Sprint(r.Body["content"]), fmt.Sprint("more ", 6+i)) {
			t.Fatalf("reply %d: %+v", i, r)
		}
	}
	if e.st.topics["t1"].Mirrored != 8 {
		t.Fatal("mirrored", e.st.topics["t1"].Mirrored)
	}
}

func TestTopicMirrorResumesAfterRestart(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "p1", 1)
	mustTopic(t, e.notifier(t, true, stubEvents{}), "t1")
	for range 3 {
		e.w.addCommit("t1", "comment", "more")
	}
	ctx, cancel := context.WithCancel(context.Background())
	e.st.onSaveTopic = func(tp notify.TaskTopic) {
		if tp.Mirrored == 3 { // the second new commit was replied and saved
			cancel()
		}
	}
	if err := e.notifier(t, true, stubEvents{}).topic(ctx, "t1"); !errors.Is(err, context.Canceled) {
		t.Fatal("cancel not reported", err)
	}
	e.st.onSaveTopic = nil
	if got := len(e.f.ops("reply")); got != 2 {
		t.Fatalf("%d replies before restart", got)
	}
	mustTopic(t, e.notifier(t, true, stubEvents{}), "t1")
	lines := e.f.replyLines()
	if len(lines) != 3 || !strings.Contains(lines[2], "more 4") {
		t.Fatalf("after restart: %v", lines)
	}
}

func TestTopicReplyRetryThenSkipNotice(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "p1", 0)
	n := e.notifier(t, true, stubEvents{})
	mustTopic(t, n, "t1")
	e.w.addCommit("t1", "comment", "first")
	e.w.addCommit("t1", "comment", "second")
	e.f.setFail(func(c feishuCall, _ int) int {
		if c.Op == "reply" && strings.Contains(fmt.Sprint(c.Body["content"]), "first") {
			return 230001
		}
		return 0
	})
	mustTopic(t, n, "t1")
	lines := e.f.replyLines()
	if len(lines) != 6 {
		t.Fatalf("replies %d: %v", len(lines), lines)
	}
	for _, l := range lines[:4] {
		if !strings.Contains(l, "first") {
			t.Fatalf("not 4 attempts of the first: %v", lines)
		}
	}
	if !strings.Contains(lines[4], "有 1 条动态未能同步") || !strings.Contains(lines[5], "second") {
		t.Fatalf("notice not before the next reply: %v", lines[4:])
	}
	if !reflect.DeepEqual(e.sleep, []time.Duration{time.Second, 4 * time.Second, 16 * time.Second}) {
		t.Fatal("backoff", e.sleep)
	}
	if tp := e.st.topics["t1"]; tp.Mirrored != 2 || tp.Skipped != 0 {
		t.Fatalf("topic %+v", tp)
	}
}

func TestTopicGroupCreateFailureRetriesNextSync(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "p1", 1)
	e.f.setFail(func(c feishuCall, _ int) int {
		if c.Op == "create" {
			return 232009
		}
		return 0
	})
	n := e.notifier(t, true, stubEvents{})
	if err := n.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if e.st.cursor != 5 || len(e.st.topics) != 0 || len(e.st.chats) != 0 {
		t.Fatalf("cursor %d topics %v chats %v", e.st.cursor, e.st.topics, e.st.chats)
	}
	e.f.setFail(nil)
	e.clock = e.clock.Add(groupRetryMin) // the next attempt waits groupRetryMin
	mustTopic(t, n, "t1")
	if len(e.f.ops("create")) != 2 || e.st.topics["t1"].RootMessageID == "" {
		t.Fatalf("group not retried: %d creates, topic %+v", len(e.f.ops("create")), e.st.topics["t1"])
	}
}

func TestTopicRootRefreshThrottled(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "p1", 1)
	n := e.notifier(t, true, stubEvents{})
	mustTopic(t, n, "t1")
	e.clock = e.clock.Add(time.Minute)
	e.w.addCommit("t1", "comment", "a")
	mustTopic(t, n, "t1")
	e.clock = e.clock.Add(3 * time.Second)
	e.w.addCommit("t1", "comment", "b")
	mustTopic(t, n, "t1")
	if got := len(e.f.ops("update")); got != 1 || !e.st.topics["t1"].Dirty {
		t.Fatalf("%d updates, topic %+v", got, e.st.topics["t1"])
	}
	// Nothing changed: no update and no new mark.
	mustTopic(t, n, "t1")
	if err := n.flushDirty(context.Background()); err != nil || len(e.f.ops("update")) != 1 {
		t.Fatal("flushed early", err)
	}
	e.clock = e.clock.Add(10 * time.Second)
	if err := n.flushDirty(context.Background()); err != nil {
		t.Fatal(err)
	}
	ups := e.f.ops("update")
	if len(ups) != 2 || e.st.topics["t1"].Dirty || !strings.Contains(fmt.Sprint(ups[1].Body["content"]), "b 3") {
		t.Fatalf("%d updates, topic %+v", len(ups), e.st.topics["t1"])
	}
}

func TestTopicRootFrozenAfterUpdateRefused(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "p1", 1)
	n := e.notifier(t, true, stubEvents{})
	mustTopic(t, n, "t1")
	e.f.setFail(func(c feishuCall, _ int) int {
		if c.Op == "update" {
			return 230031
		}
		return 0
	})
	for i := range 3 {
		e.clock = e.clock.Add(time.Minute)
		e.w.addCommit("t1", "comment", "x")
		mustTopic(t, n, "t1")
		if i == 0 && !e.st.topics["t1"].Frozen {
			t.Fatal("not frozen")
		}
	}
	if err := n.flushDirty(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := len(e.f.ops("update")); got != 1 {
		t.Fatalf("%d updates after freezing", got)
	}
	if got := len(e.f.ops("reply")); got != 3 {
		t.Fatalf("%d replies", got)
	}
}

func TestTopicGroupMembersFollowProject(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "p1", 0)
	n := e.notifier(t, true, stubEvents{kind: "access.changed", resource: "p1"})
	mustTopic(t, n, "t1")
	p := e.w.projects["p1"]
	p.Name, p.Members = "P1 新", []string{"lark:u2", "agent:a1"}
	e.w.projects["p1"] = p
	if err := n.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	add, remove, rename := e.f.ops("add"), e.f.ops("remove"), e.f.ops("rename")
	if len(add) != 1 || fmt.Sprint(add[0].Body["id_list"]) != "[u2]" ||
		len(remove) != 1 || fmt.Sprint(remove[0].Body["id_list"]) != "[u1]" ||
		len(rename) != 1 || rename[0].Body["name"] != "[TL] P1 新" {
		t.Fatalf("add %+v remove %+v rename %+v", add, remove, rename)
	}
	if c := e.st.chats["p1"]; !reflect.DeepEqual(c.Members, []string{"lark:owner", "lark:u2"}) || c.Name != "[TL] P1 新" {
		t.Fatalf("chat %+v", c)
	}
	// A project without a group gets none from a membership change.
	e.w.projects["p2"] = catalog.Project{ID: "p2", Name: "P2", Owner: "lark:owner"}
	n = e.notifier(t, true, stubEvents{kind: "access.changed", resource: "p2"})
	e.st.cursor = 0
	if err := n.Sync(context.Background()); err != nil || len(e.f.ops("create")) != 1 {
		t.Fatal("group created without a task", err)
	}
}

func TestTopicGroupMembersBatched(t *testing.T) {
	e := newTopicEnv(t)
	p := e.w.projects["p1"]
	p.Members = nil
	for i := range 120 {
		p.Members = append(p.Members, fmt.Sprintf("lark:m%03d", i))
	}
	e.w.projects["p1"] = p
	e.w.addTask("t1", "p1", 0)
	mustTopic(t, e.notifier(t, true, stubEvents{}), "t1")
	sizes := []int{len(e.f.ops("create")[0].Body["user_id_list"].([]any))}
	for _, a := range e.f.ops("add") {
		sizes = append(sizes, len(a.Body["id_list"].([]any)))
	}
	if !reflect.DeepEqual(sizes, []int{50, 50, 21}) || len(e.st.chats["p1"].Members) != 121 {
		t.Fatalf("batches %v, saved %d", sizes, len(e.st.chats["p1"].Members))
	}
}

func TestTopicParentLineOnChildDone(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("p", "p1", 0)
	e.w.addTask("c", "p1", 0)
	e.w.parent["c"] = "p"
	n := e.notifier(t, true, stubEvents{})
	mustTopic(t, n, "p")
	mustTopic(t, n, "c")
	e.w.phase["c"] = flow.PhaseCompleted
	e.w.addCommit("c", "review.approved", "ok")
	mustTopic(t, n, "c")
	mustTopic(t, n, "c") // seen once: not repeated
	var toParent []string
	for _, r := range e.f.ops("reply") {
		if r.Target == e.st.topics["p"].RootMessageID {
			toParent = append(toParent, fmt.Sprint(r.Body["content"]))
		}
	}
	if len(toParent) != 1 || !strings.Contains(toParent[0], "子任务 [title c] 已完成") {
		t.Fatalf("parent lines %v", toParent)
	}
	if e.st.topics["c"].Status != "已完成" {
		t.Fatal("status", e.st.topics["c"].Status)
	}
}

func TestTopicsOffKeepsPhaseOne(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "p1", 2)
	n := e.notifier(t, false, stubEvents{})
	if err := n.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"create", "add", "remove", "rename", "send", "reply", "update"} {
		if len(e.f.ops(op)) != 0 {
			t.Fatalf("topics off but %s called", op)
		}
	}
	if e.st.cursor != 5 {
		t.Fatal("cursor", e.st.cursor)
	}
}

// Only a lasting refusal freezes the root card: a rejected token or rate
// limiting leaves it Dirty for flushDirty to try again.
func TestTopicRootTransientRefusalStaysDirty(t *testing.T) {
	for _, c := range []struct {
		code   int
		frozen bool
	}{{99991663, false}, {99991400, false}, {230020, false}, {230031, true}} {
		e := newTopicEnv(t)
		e.w.addTask("t1", "p1", 1)
		n := e.notifier(t, true, stubEvents{})
		mustTopic(t, n, "t1")
		e.f.setFail(func(fc feishuCall, _ int) int {
			if fc.Op == "update" {
				return c.code
			}
			return 0
		})
		e.clock = e.clock.Add(time.Minute)
		e.w.addCommit("t1", "comment", "x")
		mustTopic(t, n, "t1")
		if tp := e.st.topics["t1"]; tp.Frozen != c.frozen || tp.Dirty == c.frozen {
			t.Fatalf("code %d: topic %+v", c.code, tp)
		}
		e.f.setFail(nil)
		e.clock = e.clock.Add(time.Minute)
		if err := n.flushDirty(context.Background()); err != nil {
			t.Fatal(err)
		}
		want := 2
		if c.frozen {
			want = 1
		}
		if got := len(e.f.ops("update")); got != want || e.st.topics["t1"].Dirty {
			t.Fatalf("code %d: %d updates, topic %+v", c.code, got, e.st.topics["t1"])
		}
	}
}

// During an outage one pass backs off once: after the first reply is given
// up, every later one is tried once.
func TestTopicReplyOutageBoundedBackoff(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "p1", 0)
	n := e.notifier(t, true, stubEvents{})
	mustTopic(t, n, "t1")
	for range 3 {
		e.w.addCommit("t1", "comment", "down")
	}
	e.f.setFail(func(c feishuCall, _ int) int {
		if c.Op == "reply" {
			return 230001
		}
		return 0
	})
	mustTopic(t, n, "t1")
	if !reflect.DeepEqual(e.sleep, []time.Duration{time.Second, 4 * time.Second, 16 * time.Second}) {
		t.Fatal("backoff", e.sleep)
	}
	// 4 tries of the first; then per commit one notice try (it fails, so the
	// commit itself is not sent).
	if got := len(e.f.ops("reply")); got != 6 {
		t.Fatalf("%d reply calls", got)
	}
	if tp := e.st.topics["t1"]; tp.Mirrored != 3 || tp.Skipped != 3 {
		t.Fatalf("topic %+v", tp)
	}
}

// A notice that cannot be sent skips its commit too, so the next notice
// carries the right count and comes before any later reply.
func TestTopicNoticeFailureSkipsCommit(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "p1", 0)
	n := e.notifier(t, true, stubEvents{})
	mustTopic(t, n, "t1")
	e.w.addCommit("t1", "comment", "first")
	e.w.addCommit("t1", "comment", "second")
	e.f.setFail(func(c feishuCall, _ int) int {
		body := fmt.Sprint(c.Body["content"])
		if c.Op == "reply" && (strings.Contains(body, "first") || strings.Contains(body, "未能同步")) {
			return 230001
		}
		return 0
	})
	mustTopic(t, n, "t1")
	for _, l := range e.f.replyLines() {
		if strings.Contains(l, "second") {
			t.Fatal("commit sent after its notice failed", e.f.replyLines())
		}
	}
	if tp := e.st.topics["t1"]; tp.Skipped != 2 || tp.Mirrored != 2 {
		t.Fatalf("topic %+v", tp)
	}
	e.f.setFail(nil)
	e.w.addCommit("t1", "comment", "third")
	mustTopic(t, n, "t1")
	lines := e.f.replyLines()
	last := lines[len(lines)-2:]
	if !strings.Contains(last[0], "有 2 条动态未能同步") || !strings.Contains(last[1], "third") {
		t.Fatalf("after recovery: %v", last)
	}
}

func mustSync(t *testing.T, n *Notifier) {
	t.Helper()
	if err := n.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// resync replays the one stub event (task t1 changed) on the next Sync.
func (e *topicEnv) resync(t *testing.T, n *Notifier) {
	t.Helper()
	e.st.cursor = 0
	mustSync(t, n)
}

func mustContain(t *testing.T, what, got string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(got, w) {
			t.Fatalf("%s lacks %q: %s", what, w, got)
		}
	}
}

// A question on a project task to a group member: the action card, a reply
// that @s the addressee, is the question's only line in the topic (it is not
// mirrored as well); nothing by DM.
func TestTopicActionCardRepliedInThread(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "p1", 1)
	n := e.notifier(t, true, stubEvents{})
	mustSync(t, n)
	root := e.st.topics["t1"].RootMessageID
	e.w.ask("t1", "q1", "lark:u1")
	e.resync(t, n)
	if sends := e.f.ops("send"); len(sends) != 1 || sends[0].Target != "oc_1" {
		t.Fatalf("sends besides the root card: %+v", sends)
	}
	replies := e.f.ops("reply")
	if len(replies) != 1 {
		t.Fatalf("replies %+v", replies)
	}
	if e.st.topics["t1"].Mirrored != e.w.seq {
		t.Fatal("question not counted as mirrored", e.st.topics["t1"].Mirrored)
	}
	card := replies[0]
	if card.Target != root || card.Body["msg_type"] != "interactive" {
		t.Fatalf("card reply %+v", card)
	}
	mustContain(t, "card", fmt.Sprint(card.Body["content"]), `\u003cat id=u1\u003e`, "有人向你提问", `"q":"q1"`)
	d := e.st.rows["lark:u1/t1"]
	if d.MessageID == "" || d.MessageID == root || d.Object != "q1" {
		t.Fatalf("delivery %+v", d)
	}
	e.resync(t, n) // already pushed: not again
	if got := len(e.f.ops("reply")); got != 1 {
		t.Fatalf("%d replies after resync", got)
	}
}

// Someone outside the project gets the card by DM, without an @, and the
// topic says who was notified.
func TestTopicActionCardOutsiderGetsDirect(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "p1", 1)
	n := e.notifier(t, true, stubEvents{})
	mustSync(t, n)
	e.w.ask("t1", "q1", "lark:x1")
	e.resync(t, n)
	var dms []feishuCall
	for _, s := range e.f.ops("send") {
		if s.Target == "x1" {
			dms = append(dms, s)
		}
	}
	if len(dms) != 1 || strings.Contains(fmt.Sprint(dms[0].Body["content"]), "at id") {
		t.Fatalf("DMs %+v", dms)
	}
	lines := e.f.replyLines()
	if len(lines) != 2 || !strings.Contains(lines[1], "已通知 小红 处理") {
		t.Fatalf("replies %v", lines)
	}
	if d := e.st.rows["lark:x1/t1"]; d.MessageID == "" || strings.Contains(fmt.Sprint(e.f.ops("reply")[1].Body["msg_type"]), "interactive") {
		t.Fatalf("delivery %+v", d)
	}
	e.resync(t, n) // the line comes with the push only
	if got := len(e.f.replyLines()); got != 2 {
		t.Fatalf("%d replies after resync", got)
	}
}

// Opening the topic moves the card already sent by DM: the DM turns static,
// the card is replied into the topic, the record names the new message, and
// later syncs push nothing more. A wait known but not pushed is sent there too.
func TestTopicMovesExistingDirectCard(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "p1", 1)
	e.w.ask("t1", "q1", "lark:u1")
	mustSync(t, e.notifier(t, false, stubEvents{}))
	dm := e.st.rows["lark:u1/t1"].MessageID
	if sends := e.f.ops("send"); len(sends) != 1 || sends[0].Target != "u1" || dm == "" {
		t.Fatalf("phase one DM %+v", sends)
	}
	n := e.notifier(t, true, stubEvents{})
	e.resync(t, n)
	ups := e.f.ops("update")
	if len(ups) != 1 || ups[0].Target != dm {
		t.Fatalf("updates %+v", ups)
	}
	mustContain(t, "moved DM", fmt.Sprint(ups[0].Body["content"]), "已移到项目群")
	replies := e.f.ops("reply")
	if len(replies) != 1 || replies[0].Target != e.st.topics["t1"].RootMessageID {
		t.Fatalf("replies %+v", replies)
	}
	mustContain(t, "card", fmt.Sprint(replies[0].Body["content"]), `\u003cat id=u1\u003e`, "有人向你提问")
	if got := e.st.rows["lark:u1/t1"].MessageID; got == dm || got == "" {
		t.Fatal("record still names", got)
	}
	e.resync(t, n)
	if len(e.f.ops("reply")) != 1 || len(e.f.ops("send")) != 2 || len(e.f.ops("update")) != 1 {
		t.Fatalf("pushed again: %d replies %d sends %d updates",
			len(e.f.ops("reply")), len(e.f.ops("send")), len(e.f.ops("update")))
	}

	// Known but not pushed (the DM send had failed): sent into the topic.
	e = newTopicEnv(t)
	e.w.addTask("t1", "p1", 1)
	e.w.ask("t1", "q1", "lark:u1")
	e.st.rows["lark:u1/t1"] = notify.Delivery{Tenant: "t", Subject: "lark:u1", TaskID: "t1", Role: "addressee", Object: "q1"}
	n = e.notifier(t, true, stubEvents{})
	mustSync(t, n)
	if len(e.f.ops("update")) != 0 || len(e.f.ops("reply")) != 1 || e.st.rows["lark:u1/t1"].MessageID == "" {
		t.Fatalf("unpushed wait: %d updates %d replies, record %+v",
			len(e.f.ops("update")), len(e.f.ops("reply")), e.st.rows["lark:u1/t1"])
	}
}

// Another group member clicking someone's card is told whose it is; nothing
// runs (nopQuestion would panic on Answer).
func TestTopicCardClickedByOtherMember(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "p1", 1)
	e.w.ask("t1", "q1", "lark:u1")
	n := e.notifier(t, true, stubEvents{})
	mustSync(t, n)
	var cb action
	cb.EventID, cb.OperatorID = "ev1", "owner"
	cb.Value = cbValue{A: "answer", T: "t1", Q: "q1"}
	cb.FormValue = map[string]any{"answer": "好"}
	cb.OpenMessageID = e.st.rows["lark:u1/t1"].MessageID
	if kind, toast := n.act(context.Background(), cb); kind != "error" || toast != "这张卡片是给 小明 的" {
		t.Fatalf("toast %s %q", kind, toast)
	}
	cb.OpenMessageID = "om_unknown"
	if _, toast := n.act(context.Background(), cb); toast != toastStale {
		t.Fatalf("unknown card toast %q", toast)
	}
}

// A task created after topics were enabled is mirrored from its first commit
// (its task.created line is the root card itself and is skipped), even when it
// was created and commented on within one Sync. A task from before keeps the
// no-replay baseline, and the start is recorded once.
func TestTopicNewTaskMirroredFromFirstCommit(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("old", "p1", 2)
	setSeq(e.w, "old", 2)
	e.w.addTask("t1", "p1", 0)
	setSeq(e.w, "t1", 4)
	e.w.addCommit("t1", "task.created", "")
	e.w.addCommit("t1", "comment", "hello")
	n := e.notifier(t, true, stubEvents{})
	e.st.cursor = 3 // topics enabled with the cursor at 3: t1 is newer
	if err := n.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !e.st.startOK || e.st.start != 3 {
		t.Fatalf("topics start %d %v", e.st.start, e.st.startOK)
	}
	lines := e.f.replyLines()
	if len(lines) != 1 || !strings.Contains(lines[0], "hello") {
		t.Fatalf("new task's topic: %v", lines)
	}
	if tp := e.st.topics["t1"]; tp.Mirrored != 4 {
		t.Fatalf("topic %+v", tp)
	}
	// After a restart the recorded start holds: the older task opens with no
	// replay, though the cursor has moved on.
	n = e.notifier(t, true, stubEvents{kind: "task.changed", resource: "old"})
	e.st.cursor = 0
	if err := n.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if e.st.start != 3 || e.st.topics["old"].Mirrored != 2 || len(e.f.replyLines()) != 1 {
		t.Fatalf("start %d, old topic %+v, replies %v", e.st.start, e.st.topics["old"], e.f.replyLines())
	}
}

func setSeq(w *world, id string, seq int64) {
	t := w.tasks[id]
	t.Sequence = seq
	w.tasks[id] = t
}

// A deactivated member leaves every project group: a member change (an
// access.changed naming a subject) resyncs the tenant's existing groups, and
// only active members are kept.
func TestTopicGroupDropsDeactivatedMember(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "p1", 0)
	e.w.projects["p2"] = catalog.Project{ID: "p2", Name: "P2", Owner: "lark:u1"}
	e.w.addTask("t2", "p2", 0)
	mustSync(t, e.notifier(t, true, stubEvents{}))
	mustTopic(t, e.notifier(t, true, stubEvents{}), "t2")
	e.inactive["lark:u1"] = true
	n := e.notifier(t, true, stubEvents{kind: "access.changed", resource: "lark:u1"})
	e.st.cursor = 0
	mustSync(t, n)
	removes := e.f.ops("remove")
	if len(removes) != 2 || fmt.Sprint(removes[0].Body["id_list"]) != "[u1]" || fmt.Sprint(removes[1].Body["id_list"]) != "[u1]" {
		t.Fatalf("removes %+v", removes)
	}
	if c := e.st.chats["p1"]; !reflect.DeepEqual(c.Members, []string{"lark:owner"}) {
		t.Fatalf("p1 chat %+v", c)
	}
	if c := e.st.chats["p2"]; len(c.Members) != 0 {
		t.Fatalf("p2 chat %+v", c)
	}
}

// A mirrored commit lists its files by name and its links.
func TestTopicReplyListsAttachments(t *testing.T) {
	e := newTopicEnv(t)
	e.w.files = map[string]string{"f1": "设计.pdf"}
	e.w.addTask("t1", "p1", 1)
	n := e.notifier(t, true, stubEvents{})
	mustTopic(t, n, "t1")
	e.w.addCommit("t1", "result", "done")
	cs := e.w.commits["t1"]
	cs[len(cs)-1].Files = []string{"f1", "f9"}
	cs[len(cs)-1].Links = []commit.Link{{URL: "https://x.example/doc", Title: "文档"}}
	mustTopic(t, n, "t1")
	lines := e.f.replyLines()
	if len(lines) != 1 {
		t.Fatalf("replies %v", lines)
	}
	mustContain(t, "reply", lines[0], "附件：设计.pdf、f9", "链接：", "文档", "https://x.example/doc")
}

// Moving a DM card pushes it into the topic first; the DM card is turned
// static only after that push is recorded, so a storage fault leaves it live.
func TestTopicMoveKeepsDirectCardOnPushFault(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "p1", 1)
	e.w.ask("t1", "q1", "lark:u1")
	mustSync(t, e.notifier(t, false, stubEvents{}))
	dm := e.st.rows["lark:u1/t1"].MessageID
	e.st.saveErr = errors.New("db down")
	e.st.cursor = 0
	if err := e.notifier(t, true, stubEvents{}).Sync(context.Background()); !errors.Is(err, e.st.saveErr) {
		t.Fatal("storage fault not reported", err)
	}
	if ups := e.f.ops("update"); len(ups) != 0 {
		t.Fatalf("DM card %s turned static before the push was recorded: %+v", dm, ups)
	}
	if got := e.st.rows["lark:u1/t1"].MessageID; got != dm {
		t.Fatal("record changed", got)
	}
	// The order on success: the topic card goes out, then the DM turns static.
	e = newTopicEnv(t)
	e.w.addTask("t1", "p1", 1)
	e.w.ask("t1", "q1", "lark:u1")
	mustSync(t, e.notifier(t, false, stubEvents{}))
	e.resync(t, e.notifier(t, true, stubEvents{}))
	var order []string
	for _, c := range e.f.calls {
		if c.Op == "reply" || c.Op == "update" {
			order = append(order, c.Op)
		}
	}
	if strings.Join(order, ",") != "reply,update" {
		t.Fatalf("order %v", order)
	}
}

// A failed (not lasting) root update is retried no sooner than
// refreshInterval after the attempt, not on every poll.
func TestTopicRootFailedUpdateRetrySpaced(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "p1", 1)
	n := e.notifier(t, true, stubEvents{})
	mustTopic(t, n, "t1")
	e.f.setFail(func(c feishuCall, _ int) int {
		if c.Op == "update" {
			return 230020
		}
		return 0
	})
	e.clock = e.clock.Add(time.Minute)
	e.w.addCommit("t1", "comment", "x")
	mustTopic(t, n, "t1")
	for range 3 {
		e.clock = e.clock.Add(3 * time.Second)
		if err := n.flushDirty(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(e.f.ops("update")); got != 1 {
		t.Fatalf("%d update attempts within %s", got, refreshInterval)
	}
	e.clock = e.clock.Add(time.Second)
	if err := n.flushDirty(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := len(e.f.ops("update")); got != 2 || !e.st.topics["t1"].Dirty {
		t.Fatalf("%d update attempts after %s, topic %+v", got, refreshInterval, e.st.topics["t1"])
	}
}

// A move whose topic send fails keeps the DM card and its record: the DM card
// stays valid. The move is not retried later (the record still covers the
// wait), so nothing is sent twice.
func TestTopicMoveKeepsDirectCardOnSendFailure(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "p1", 1)
	e.w.ask("t1", "q1", "lark:u1")
	mustSync(t, e.notifier(t, false, stubEvents{}))
	dm := e.st.rows["lark:u1/t1"]
	e.f.setFail(func(c feishuCall, _ int) int {
		if c.Op == "reply" {
			return 230001
		}
		return 0
	})
	n := e.notifier(t, true, stubEvents{})
	e.resync(t, n)
	if ups := e.f.ops("update"); len(ups) != 0 {
		t.Fatalf("DM card turned static though the topic send failed: %+v", ups)
	}
	if got := e.st.rows["lark:u1/t1"]; got != dm {
		t.Fatalf("record %+v, want %+v", got, dm)
	}
	e.f.setFail(nil)
	e.resync(t, n)
	if len(e.f.ops("update")) != 0 || len(e.f.ops("reply")) != 1 || e.st.rows["lark:u1/t1"] != dm {
		t.Fatalf("after recovery: %d updates %d replies, record %+v",
			len(e.f.ops("update")), len(e.f.ops("reply")), e.st.rows["lark:u1/t1"])
	}
}

// assigned makes lark:u1 the handler the task waits on, on basis version 1.
func (w *world) assigned(taskID string) {
	t := w.tasks[taskID]
	t.BasisVersion = 1
	w.tasks[taskID] = t
	w.tweak[taskID] = func(v *taskview.View) {
		v.NextActor, v.Participants = taskview.ActorAssignee, []string{"lark:u1"}
		v.ForMe = v.Viewer == "lark:u1"
	}
}

// cards are the interactive messages sent or replied, in order.
func (f *fakeFeishu) cards() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if (c.Op == "send" || c.Op == "reply") && c.Body["msg_type"] == "interactive" {
			out = append(out, fmt.Sprint(c.Body["content"]))
		}
	}
	return out
}

// A requirement change gives the human handler a new card saying so: the new
// basis is a new waiting, not swallowed as the card already sent.
func TestCardRequirementUpdatedReachesHandler(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "", 1)
	e.w.assigned("t1")
	n := e.notifier(t, false, stubEvents{})
	mustSync(t, n)
	if cs := e.f.cards(); len(cs) != 1 || !strings.Contains(cs[0], "分给你处理") {
		t.Fatalf("first card %v", cs)
	}
	e.resync(t, n) // same basis: nothing new
	if got := len(e.f.cards()); got != 1 {
		t.Fatalf("%d cards on an unchanged basis", got)
	}
	tk := e.w.tasks["t1"]
	tk.BasisVersion, tk.Goal = 2, "新的期望结果"
	e.w.tasks["t1"] = tk
	e.w.addCommit("t1", "task.basis", "")
	e.resync(t, n)
	cs := e.f.cards()
	if len(cs) != 2 {
		t.Fatalf("cards after the requirement change: %v", cs)
	}
	mustContain(t, "updated card", cs[1], "要求已更新", "新的期望结果")
	if strings.Contains(cs[1], "分给你处理") {
		t.Fatal("updated card still says assigned", cs[1])
	}
	if d := e.st.rows["lark:u1/t1"]; d.Object != "2" || d.MessageID == "" {
		t.Fatalf("delivery %+v", d)
	}
}

// A handler delivery written before deliveries kept the basis (Object "")
// is the card of the current basis: the first sync after the upgrade neither
// marks it 已变化 nor sends a 要求已更新 card.
func TestCardLegacyHandlerDeliveryIsCurrent(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "", 1)
	e.w.assigned("t1")
	n := e.notifier(t, false, stubEvents{})
	mustSync(t, n)
	d := e.st.rows["lark:u1/t1"]
	if d.Role != "assignee" || d.MessageID == "" {
		t.Fatalf("delivery %+v", d)
	}
	d.Object = ""
	e.st.rows["lark:u1/t1"] = d
	before := len(e.f.calls)
	e.resync(t, n)
	if got := len(e.f.cards()); got != 1 {
		t.Fatalf("%d cards after the upgrade", got)
	}
	for _, c := range e.f.calls[before:] {
		if strings.Contains(fmt.Sprint(c.Body), noteMoved) {
			t.Fatal("legacy card marked changed", c)
		}
	}
	// The record now keeps the basis, so a later change still reaches them.
	tk := e.w.tasks["t1"]
	tk.BasisVersion = 2
	e.w.tasks["t1"] = tk
	e.w.addCommit("t1", "task.basis", "")
	e.resync(t, n)
	if cs := e.f.cards(); len(cs) != 2 || !strings.Contains(cs[1], "要求已更新") {
		t.Fatalf("cards after a later change %v", cs)
	}
}

// A returned result reaches the handler as 被退回 with the reason as summary.
func TestCardRejectedShowsReason(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "", 1)
	e.w.assigned("t1")
	assign := e.w.tweak["t1"]
	e.w.tweak["t1"] = func(v *taskview.View) {
		assign(v)
		v.Result = &delivery.Result{CommitID: "c9"}
		v.ResultCommit = &commit.Commit{ID: "c9", Body: "结果正文", BasisVersion: 1}
		v.Review = &acceptance.Review{CommitID: "c9", Reviewer: "lark:owner", Outcome: acceptance.OutcomeRejected,
			Reason: "缺少截图", BasisVersion: 1}
	}
	mustSync(t, e.notifier(t, false, stubEvents{}))
	cs := e.f.cards()
	if len(cs) != 1 {
		t.Fatalf("cards %v", cs)
	}
	mustContain(t, "returned card", cs[0], "被退回", "缺少截图")
	if strings.Contains(cs[0], "分给你处理") || strings.Contains(cs[0], "结果正文") {
		t.Fatal("returned card", cs[0])
	}
}

// The note a card ends with says what happened.
func TestCardEndNoteSaysWhy(t *testing.T) {
	for _, c := range []struct {
		label, want string
		change      func(w *world)
	}{
		{"completed", "任务已完成", func(w *world) { w.phase["t1"], w.tweak["t1"] = flow.PhaseCompleted, nil }},
		{"cancelled", "任务已取消", func(w *world) { w.phase["t1"], w.tweak["t1"] = flow.PhaseCancelled, nil }},
		{"handed over", "已转交他人", func(w *world) {
			w.tweak["t1"] = func(v *taskview.View) { v.Assignee, v.NextActor = "lark:u2", taskview.ActorAssignee }
		}},
		{"other", "已处理", func(w *world) { w.tweak["t1"] = nil }},
	} {
		e := newTopicEnv(t)
		e.w.addTask("t1", "", 1)
		e.w.assigned("t1")
		n := e.notifier(t, false, stubEvents{})
		mustSync(t, n)
		c.change(e.w)
		e.resync(t, n)
		ups := e.f.ops("update")
		if len(ups) != 1 {
			t.Fatalf("%s: updates %+v", c.label, ups)
		}
		mustContain(t, c.label, fmt.Sprint(ups[0].Body["content"]), c.want)
	}
}

// A human result the owner gets a review card for is not mirrored as well; one
// nobody reviews is.
func TestTopicHumanResultWithReviewCardNotMirrored(t *testing.T) {
	for _, reviewed := range []bool{true, false} {
		e := newTopicEnv(t)
		e.w.addTask("t1", "p1", 1)
		n := e.notifier(t, true, stubEvents{})
		mustSync(t, n)
		e.w.addCommit("t1", "result", "做完了")
		res := e.w.commits["t1"][len(e.w.commits["t1"])-1]
		e.w.tweak["t1"] = func(v *taskview.View) {
			v.Result, v.ResultCommit = &delivery.Result{CommitID: res.ID}, &res
			if reviewed {
				v.Review = &acceptance.Review{CommitID: res.ID, Reviewer: "lark:owner", Outcome: acceptance.OutcomePending}
				v.NextActor, v.ForMe = taskview.ActorReviewer, v.Viewer == "lark:owner"
			}
		}
		e.resync(t, n)
		lines := strings.Join(e.f.replyLines(), "\n")
		if mirrored := strings.Contains(lines, "（提交结果）"); mirrored == reviewed {
			t.Fatalf("reviewed=%v: replies %s", reviewed, lines)
		}
		if reviewed && !strings.Contains(lines, "等你验收") {
			t.Fatalf("no review card: %s", lines)
		}
	}
}

func TestTopicAgentCommentRepliesAndUpdatesRoot(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "p1", 1)
	n := e.notifier(t, true, stubEvents{})
	mustSync(t, n)
	e.w.addCommit("t1", "comment", "跑完单测")
	cs := e.w.commits["t1"]
	cs[len(cs)-1].Author = "agent:a1"
	e.clock = e.clock.Add(refreshInterval)
	e.resync(t, n)
	if lines := e.f.replyLines(); len(lines) != 1 || !strings.Contains(lines[0], "助手（留言）：跑完单测") {
		t.Fatalf("agent comment replies: %v", lines)
	}
	if e.st.topics["t1"].Mirrored != e.w.seq {
		t.Fatal("agent comment not counted", e.st.topics["t1"].Mirrored)
	}
	ups := e.f.ops("update")
	if len(ups) != 1 {
		t.Fatalf("root updates %+v", ups)
	}
	mustContain(t, "root", fmt.Sprint(ups[0].Body["content"]), "最新：助手（留言）：跑完单测")
	e.w.addCommit("t1", "comment", "看过了")
	e.resync(t, n)
	if lines := e.f.replyLines(); len(lines) != 2 || !strings.Contains(lines[1], "小明（留言）：看过了") {
		t.Fatalf("person comment replies: %v", lines)
	}
}

// A question card answered by its addressee, who is also the handler, keeps
// the question and shows the answer when it turns static: 已回答, not 已变化.
func TestCardAnsweredKeepsQuestion(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "", 1)
	e.w.tweak["t1"] = func(v *taskview.View) {
		if len(v.Questions) == 0 {
			v.NextActor, v.Participants = taskview.ActorAssignee, []string{"lark:u1"}
			v.ForMe = v.Viewer == "lark:u1"
		}
	}
	n := e.notifier(t, false, stubEvents{})
	mustSync(t, n)
	e.w.ask("t1", "q1", "lark:u1")
	e.resync(t, n)
	card := e.st.rows["lark:u1/t1"]
	if card.Role != "addressee" || card.MessageID == "" {
		t.Fatalf("question card record %+v", card)
	}
	e.w.answer("t1", "q1", "按周")
	e.resync(t, n)
	var got string
	for _, c := range e.f.ops("update") {
		if c.Target == card.MessageID {
			got = fmt.Sprint(c.Body["content"])
		}
	}
	mustContain(t, "answered card", got, "老板 的提问", "能否确认", "小明 的回答：按周", noteAnswered)
	if strings.Contains(got, noteMoved) || strings.Contains(got, "behaviors\":[{\"type\":\"callback") {
		t.Fatalf("answered card: %s", got)
	}
}

func TestPrivateCardStaysOutOfProjectTopic(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "p1", 1)
	n := e.notifier(t, true, stubEvents{})
	mustSync(t, n)
	if e.st.topics["t1"].RootMessageID == "" {
		t.Fatal("missing topic")
	}
	replies := len(e.f.ops("reply"))
	id, err := n.deliver(t.Context(), "lark:u1", "t1", cardInput{Role: "owner", Title: "plan", Private: true})
	sends := e.f.ops("send")
	if err != nil || id == "" || len(sends) == 0 || sends[len(sends)-1].Target != "u1" || len(e.f.ops("reply")) != replies {
		t.Fatal("private card routed to group", sends, err)
	}
}

type topicAgents struct{ namedMembers }

func (topicAgents) AgentsOf(_ context.Context, _, owner string) ([]az.MemberOption, error) {
	if owner != "lark:u1" {
		return nil, nil
	}
	return []az.MemberOption{{Subject: "agent:b", Name: "B"}, {Subject: "agent:c", Name: "C"}, {Subject: "agent:d", Name: "D"}, {Subject: "agent:a1", Name: "bot001"}}, nil
}

type topicExec struct {
	nopExec
	calls int
}

func (x *topicExec) Assign(_ context.Context, token, key string, in execution.Assignment) (flow.Ref, error) {
	x.calls++
	if token != "tok:lark:u1" || key != "lark:ev" || in.TaskID != "t1" || in.Subject != "agent:a1" {
		return flow.Ref{}, errors.New("wrong delegation")
	}
	return flow.Ref{}, nil
}
func TestTopicRootDelegate(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "p1", 1)
	e.w.tweak["t1"] = func(v *taskview.View) {
		v.Task.BasisVersion = 2
		v.NextActor = taskview.ActorAssignee
		v.ForMe = v.Viewer == v.Assignee
		v.CanAssign = v.ForMe
	}
	n := e.notifier(t, true, stubEvents{})
	x := &topicExec{}
	n.d.Members = topicAgents{}
	n.d.Executions = x
	mustSync(t, n)
	mustContain(t, "root", fmt.Sprint(e.f.ops("send")[0].Body["content"]), "交给 Agent", `"a":"delegate_pick"`, `"b":2`, `"value":"agent:a1"`)
	a := action{EventID: "ev", OperatorID: "u1", OpenMessageID: e.st.topics["t1"].RootMessageID, Option: "agent:a1", Value: cbValue{A: "delegate_pick", T: "t1", B: 2}}
	for _, change := range []func(*action){
		func(b *action) { b.OperatorID = "owner" },
		func(b *action) { b.Option = "agent:other" },
		func(b *action) { b.OpenMessageID = "wrong" },
		func(b *action) { b.Value.B = 1 },
	} {
		b := a
		change(&b)
		if k, _ := n.act(context.Background(), b); k == chat.ToastSuccess || x.calls != 0 {
			t.Fatal("unauthorized click", b)
		}
	}
	if k, msg := n.act(context.Background(), a); k != chat.ToastSuccess || x.calls != 1 {
		t.Fatal(k, msg, x.calls)
	}
	e.w.phase["t1"] = flow.PhaseCompleted
	if k, _ := n.act(context.Background(), a); k == chat.ToastSuccess || x.calls != 1 {
		t.Fatal("stale click")
	}
}

func TestTopicAgentResultRepliedOnceAlongsideReviewCard(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "p1", 1)
	n := e.notifier(t, true, stubEvents{})
	mustSync(t, n)
	root := e.st.topics["t1"].RootMessageID
	e.w.addCommit("t1", "result", "接收到任务")
	cs := e.w.commits["t1"]
	res := &cs[len(cs)-1]
	res.Author, res.OwnerID = "agent:a1", "lark:u1"
	res.Links = []commit.Link{{Title: "交付链接", URL: "https://example.org/result"}}
	e.w.tweak["t1"] = func(v *taskview.View) {
		v.Result, v.ResultCommit = &delivery.Result{CommitID: res.ID}, res
		v.Review = &acceptance.Review{CommitID: res.ID, Reviewer: "lark:owner", Outcome: acceptance.OutcomePending}
		v.NextActor, v.ForMe = taskview.ActorReviewer, v.Viewer == "lark:owner"
	}
	e.resync(t, n)
	e.resync(t, n)
	replies := e.f.ops("reply")
	if len(replies) != 2 || replies[0].Target != root || replies[1].Target != root || replies[0].Body["msg_type"] != "post" || replies[1].Body["msg_type"] != "interactive" {
		t.Fatalf("expected one result and one review card in original thread: %+v", replies)
	}
	mustContain(t, "result", fmt.Sprint(replies[0].Body["content"]), "助手（提交结果）：接收到任务", "https://example.org/result")
	mustContain(t, "review", fmt.Sprint(replies[1].Body["content"]), "等你验收")
}

func TestIntakeCardTitle(t *testing.T) {
	n := newTopicEnv(t).notifier(t, true, stubEvents{})
	n.d.Members = topicAgents{}
	const title = "有人希望你的 Agent 处理任务"
	var v taskview.View
	v.Task.Title = "分析订单"
	v.Questions = []taskview.OpenQuestion{{Question: question.Question{ID: "q1", Addressee: "lark:u1"},
		Body: title + "\n请确认", Options: []string{"交给 Agent", "自己处理"}}}
	for _, tc := range []struct{ asker, want string }{{"agent:a1", title}, {"agent:other", v.Task.Title}} {
		v.Assignee, v.Questions[0].Asker = tc.asker, tc.asker
		in := n.cardFor(context.Background(), "lark:u1", wait{role: taskview.ActorAddressee, view: v})
		card := parse(t, renderCard(in))
		if got := card["header"].(node)["title"].(node)["content"]; got != tc.want {
			t.Fatalf("title = %v, want %s", got, tc.want)
		}
		mustContain(t, "card", fmt.Sprint(card), v.Task.Title, "请确认", "交给 Agent", "自己处理")
	}
}
