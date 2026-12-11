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

	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/catalog"
	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/notify"
	"github.com/lengzhao/taskloom/cap/task"
	"github.com/lengzhao/taskloom/cap/taskview"
)

// The notifier logs every Feishu failure; the tests provoke many on purpose.
func init() { slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil))) }

// feishuCall is one request the fake Feishu received.
type feishuCall struct {
	Op, Target string // Op: create, add, remove, rename, send, reply, update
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
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	c := feishuCall{Body: body}
	parts := strings.Split(path, "/") // im v1 chats|messages [id] [members|reply]
	switch {
	case parts[2] == "chats" && len(parts) == 3:
		c.Op = "create"
	case parts[2] == "chats" && len(parts) == 5 && r.Method == http.MethodPost:
		c.Op, c.Target = "add", parts[3]
	case parts[2] == "chats" && len(parts) == 5:
		c.Op, c.Target = "remove", parts[3]
	case parts[2] == "chats":
		c.Op, c.Target = "rename", parts[3]
	case len(parts) == 3:
		c.Op, c.Target = "send", fmt.Sprint(body["receive_id"])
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
	seq      int64
}

func newWorld() *world {
	return &world{tasks: map[string]task.Task{}, phase: map[string]flow.Phase{}, parent: map[string]string{},
		commits: map[string][]commit.Commit{}, projects: map[string]catalog.Project{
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

type worldTasks struct{ w *world }

func (s worldTasks) GetTask(_ context.Context, _, id string) (task.Task, error) {
	t, ok := s.w.tasks[id]
	if !ok {
		return t, fault.ErrNotFound
	}
	return t, nil
}
func (worldTasks) AssignedBy(context.Context, string, string) (string, error) { return "", nil }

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

type namedMembers struct{ stubMembers }

func (namedMembers) ListActiveMembers(_ context.Context, _ string, q az.MemberQuery) ([]az.MemberOption, error) {
	if q.Kind != "" {
		return nil, nil
	}
	return []az.MemberOption{{Subject: "lark:owner", Name: "老板"}, {Subject: "lark:u1", Name: "小明"}}, nil
}

type topicEnv struct {
	f     *fakeFeishu
	w     *world
	st    *memStore
	sleep []time.Duration
	clock time.Time
}

func newTopicEnv(t *testing.T) *topicEnv {
	return &topicEnv{f: newFakeFeishu(t), w: newWorld(), st: &memStore{rows: map[string]notify.Delivery{}}, clock: time.Unix(1_000_000, 0)}
}

// notifier builds a Notifier over the env; ev nil serves no events.
func (e *topicEnv) notifier(t *testing.T, topics bool, ev stubEvents) *Notifier {
	t.Helper()
	n, err := New(Config{Tenant: "t", Provider: "lark", AppID: "a", AppSecret: "s", EncryptKey: "k",
		APIBase: e.f.srv.URL, AppURL: "http://127.0.0.1:8080/", Topics: topics},
		Deps{Events: ev, Vouch: stubVouch{}, Members: namedMembers{}, Tasks: worldTasks{e.w},
			Queries: worldQueries{w: e.w}, Store: e.st, Executions: nopExec{}, Reviews: nopReview{}, Questions: nopQuestion{},
			Projects: worldProjects{e.w}, Commits: worldCommits{w: e.w}})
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
	if c := e.st.chats["p1"]; !reflect.DeepEqual(c.Members, []string{"lark:owner", "lark:u1"}) || c.Name != "P1" {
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
	if tp.Mirrored != 5 || tp.RootMessageID == "" || tp.Status != "小明 执行中" {
		t.Fatalf("topic %+v", tp)
	}
	sends := e.f.ops("send")
	if len(sends) != 1 || len(e.f.ops("reply")) != 0 {
		t.Fatalf("sends %d replies %d", len(sends), len(e.f.ops("reply")))
	}
	card := fmt.Sprint(sends[0].Body["content"])
	for _, want := range []string{"[小明 执行中] title t1", `\u003cat id=owner\u003e`, "小明（进度）：step 5"} {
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
		len(rename) != 1 || rename[0].Body["name"] != "P1 新" {
		t.Fatalf("add %+v remove %+v rename %+v", add, remove, rename)
	}
	if c := e.st.chats["p1"]; !reflect.DeepEqual(c.Members, []string{"lark:owner", "lark:u2"}) || c.Name != "P1 新" {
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
