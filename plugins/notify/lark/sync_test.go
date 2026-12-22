package lark

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lengzhao/taskloom/cap/acceptance"
	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/notify"
	"github.com/lengzhao/taskloom/cap/question"
	"github.com/lengzhao/taskloom/cap/record"
	"github.com/lengzhao/taskloom/cap/task"
	"github.com/lengzhao/taskloom/cap/taskview"
)

// stubEvents serves one batch at sequence 5: kind on resource, by default a
// change of task t1.
type stubEvents struct {
	record.EventLog
	kind, resource string
}

func (stubEvents) EventFloor(context.Context) (int64, error) { return 0, nil }
func (e stubEvents) ReadEvents(_ context.Context, tenant string, after int64, _ int) ([]record.Event, error) {
	if after >= 5 {
		return nil, nil
	}
	if e.kind == "" {
		e.kind, e.resource = record.EventTaskChanged, "t1"
	}
	return []record.Event{{Sequence: 5, Tenant: tenant, Resource: e.resource, Kind: e.kind}}, nil
}

type stubVouch struct{}

func (stubVouch) Vouch(_ context.Context, _, subject, _ string) (string, func(), error) {
	if subject == "agent-atlas" {
		return "", nil, az.ErrForbidden
	}
	return "tok:" + subject, func() {}, nil
}

type stubMembers struct {
	az.MemberDirectory
	humans []string
}

func (m stubMembers) ListActiveMembers(_ context.Context, _ string, q az.MemberQuery) ([]az.MemberOption, error) {
	var out []az.MemberOption
	if q.Kind == "human" {
		for _, h := range m.humans {
			out = append(out, az.MemberOption{Subject: h})
		}
	}
	return out, nil
}

func (stubMembers) AgentsOf(context.Context, string, string) ([]az.MemberOption, error) {
	return nil, nil
}

// stubTasks knows every ID as a task except "lark:" subjects.
type stubTasks struct{}

func (stubTasks) GetTask(_ context.Context, tenant, id string) (task.Task, error) {
	if strings.HasPrefix(id, "lark:") {
		return task.Task{}, fault.ErrNotFound
	}
	return task.Task{Tenant: tenant, ID: id, Title: "t", Owner: "lark:owner"}, nil
}

func (stubTasks) AssignedBy(context.Context, string, string) (string, error) {
	return "lark:owner", nil
}

func (stubTasks) InvitedBy(context.Context, az.Participant) (string, error) { return "", nil }

func (stubTasks) GetQuestion(context.Context, string, string, string) (question.Question, error) {
	return question.Question{}, fault.ErrNotFound
}

func (stubTasks) Get(context.Context, string, string, string) (commit.Commit, error) {
	return commit.Commit{}, fault.ErrNotFound
}

// stubQueries: lark:u1 waits on t1 as assignee unless err is set, which
// fails every read.
type stubQueries struct {
	taskview.Queries
	err  error
	mine *atomic.Int32 // counts whole work-list reads
}

func (q stubQueries) Read(_ context.Context, token, id string, _ taskview.TimelineFilter) (taskview.View, error) {
	if q.err != nil {
		return taskview.View{}, q.err
	}
	v := taskview.View{Task: task.Task{ID: id, Title: "t", Owner: "lark:owner"}}
	v.Viewer = strings.TrimPrefix(token, "tok:")
	v.Participants = []string{"lark:u1"}
	v.Commits = []commit.Commit{{Author: "lark:owner"}}
	v.NextActor, v.Assignee = taskview.ActorAssignee, "lark:u1"
	v.ForMe = v.Viewer == "lark:u1" && id == "t1"
	return v, nil
}
func (q stubQueries) List(_ context.Context, token string, f taskview.ListFilter) ([]taskview.Summary, string, error) {
	if q.err != nil {
		return nil, "", q.err
	}
	if f.Mine && q.mine != nil {
		q.mine.Add(1)
	}
	if token != "tok:lark:u1" {
		return nil, "", nil
	}
	return []taskview.Summary{{Task: task.Task{ID: "t1"}, NextActor: taskview.ActorAssignee, ForMe: true}}, "", nil
}

type memStore struct {
	mu     sync.Mutex
	rows   map[string]notify.Delivery
	cursor int64
	chats  map[string]notify.ProjectChat
	topics map[string]notify.TaskTopic
	// start is the recorded topics start; startOK says one was recorded.
	start   int64
	startOK bool
	// onSaveTopic runs after each saved topic.
	onSaveTopic func(notify.TaskTopic)
	// saveErr, when set, fails every SaveDelivery.
	saveErr error
	// origins are the chat origins by task/commit.
	origins map[string]notify.ChatOrigin
}

func (s *memStore) DeliveryByMessage(_ context.Context, _, messageID string) (notify.Delivery, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.rows {
		if messageID != "" && d.MessageID == messageID {
			return d, nil
		}
	}
	return notify.Delivery{}, fault.ErrNotFound
}
func (s *memStore) TaskTopicByRoot(_ context.Context, _, root string) (notify.TaskTopic, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.topics {
		if t.RootMessageID == root {
			return t, nil
		}
	}
	return notify.TaskTopic{}, fault.ErrNotFound
}
func (s *memStore) SaveChatOrigin(_ context.Context, o notify.ChatOrigin) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.origins == nil {
		s.origins = map[string]notify.ChatOrigin{}
	}
	s.origins[o.TaskID+"/"+o.CommitID] = o
	return nil
}
func (s *memStore) ChatOriginByMessage(_ context.Context, tenant, taskID, channel, messageID string) (notify.ChatOrigin, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, o := range s.origins {
		if o.Tenant == tenant && o.TaskID == taskID && o.Channel == channel && o.MessageID == messageID {
			return o, nil
		}
	}
	return notify.ChatOrigin{}, fault.ErrNotFound
}

func (s *memStore) ChatOrigin(_ context.Context, _, taskID, commitID string) (notify.ChatOrigin, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.origins[taskID+"/"+commitID]
	if !ok {
		return o, fault.ErrNotFound
	}
	return o, nil
}

func (s *memStore) Delivery(_ context.Context, _, subject, id string) (notify.Delivery, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.rows[subject+"/"+id]
	if !ok {
		return d, fault.ErrNotFound
	}
	return d, nil
}
func (s *memStore) TaskDeliveries(_ context.Context, _, id string) ([]notify.Delivery, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []notify.Delivery
	for _, d := range s.rows {
		if d.TaskID == id {
			out = append(out, d)
		}
	}
	return out, nil
}
func (s *memStore) DeliveryTasks(context.Context, string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	set := map[string]bool{}
	for _, d := range s.rows {
		set[d.TaskID] = true
	}
	return sorted(set), nil
}
func (s *memStore) SaveDelivery(ctx context.Context, d notify.Delivery) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.saveErr != nil {
		return s.saveErr
	}
	s.rows[d.Subject+"/"+d.TaskID] = d
	return nil
}
func (s *memStore) DeleteDelivery(_ context.Context, _, subject, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.rows, subject+"/"+id)
	return nil
}
func (s *memStore) NotifyCursor(context.Context, string) (int64, bool, error) {
	return s.cursor, true, nil
}
func (s *memStore) ProjectChat(_ context.Context, _, projectID string) (notify.ProjectChat, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.chats[projectID]
	if !ok {
		return c, fault.ErrNotFound
	}
	return c, nil
}
func (s *memStore) SaveProjectChat(_ context.Context, c notify.ProjectChat) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.chats == nil {
		s.chats = map[string]notify.ProjectChat{}
	}
	c.Members = append([]string(nil), c.Members...)
	s.chats[c.ProjectID] = c
	return nil
}
func (s *memStore) ProjectChats(context.Context, string) ([]notify.ProjectChat, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []notify.ProjectChat
	for _, c := range s.chats {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ProjectID < out[j].ProjectID })
	return out, nil
}
func (s *memStore) TaskTopic(_ context.Context, _, taskID string) (notify.TaskTopic, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.topics[taskID]
	if !ok {
		return t, fault.ErrNotFound
	}
	return t, nil
}
func (s *memStore) SaveTaskTopic(ctx context.Context, t notify.TaskTopic) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	s.mu.Lock()
	if s.topics == nil {
		s.topics = map[string]notify.TaskTopic{}
	}
	s.topics[t.TaskID] = t
	hook := s.onSaveTopic
	s.mu.Unlock()
	if hook != nil {
		hook(t)
	}
	return nil
}
func (s *memStore) DirtyTopics(context.Context, string) ([]notify.TaskTopic, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []notify.TaskTopic
	for _, t := range s.topics {
		if t.Dirty && !t.Frozen {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TaskID < out[j].TaskID })
	return out, nil
}
func (s *memStore) TopicsStart(context.Context, string) (int64, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.start, s.startOK, nil
}
func (s *memStore) SetTopicsStart(_ context.Context, _ string, seq int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.start, s.startOK = seq, true
	return nil
}
func (s *memStore) SetNotifyCursor(_ context.Context, _ string, seq int64) error {
	s.cursor = seq
	return nil
}

type nopExec struct{ execution.Commands }
type nopReview struct{ acceptance.Commands }
type nopQuestion struct{ question.Commands }

func newTestNotifier(t *testing.T, apiBase string, q stubQueries, st *memStore) *Notifier {
	t.Helper()
	n, err := New(Config{Tenant: "t", Provider: "lark", AppID: "a", AppSecret: "s", EncryptKey: "k",
		APIBase: apiBase, AppURL: "http://127.0.0.1:8080/"},
		Deps{Events: stubEvents{}, Vouch: stubVouch{}, Members: stubMembers{}, Tasks: stubTasks{},
			Queries: q, Store: st, Executions: nopExec{}, Reviews: nopReview{}, Questions: nopQuestion{}})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// A storage fault while judging who waits stops the batch: the cursor stays,
// the delivery stays and the live card is not turned static.
func TestSyncStorageErrorKeepsCursorAndCards(t *testing.T) {
	var calls int
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "x", "expire": 7200})
	}))
	defer srv.Close()
	live := notify.Delivery{Tenant: "t", Subject: "lark:u1", TaskID: "t1", Role: "assignee", MessageID: "om_1"}
	st := &memStore{rows: map[string]notify.Delivery{"lark:u1/t1": live}}
	n := newTestNotifier(t, srv.URL, stubQueries{err: fault.ErrUnavailable}, st)
	if err := n.Sync(context.Background()); !errors.Is(err, fault.ErrUnavailable) {
		t.Fatal("storage error swallowed", err)
	}
	if st.cursor != 0 || st.rows["lark:u1/t1"] != live || calls != 0 {
		t.Fatal("state changed on a storage error", st.cursor, st.rows, calls)
	}
	// A refused read is a plain "not waiting": the card expires.
	n = newTestNotifier(t, srv.URL, stubQueries{err: az.ErrForbidden}, st)
	if err := n.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := st.rows["lark:u1/t1"]; ok || st.cursor != 5 {
		t.Fatal("refused read did not expire the card", st.rows, st.cursor)
	}
}

// Cancelling during a send leaves delivery uncertain: it is recorded as known
// but not pushed, so a later run never sends it again.
func TestSyncCancelledSendIsNotResent(t *testing.T) {
	arrived, release := make(chan struct{}, 1), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal" {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "x", "expire": 7200})
			return
		}
		arrived <- struct{}{}
		select { // the request reached Feishu; its answer never comes back
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)
	st := &memStore{rows: map[string]notify.Delivery{}}
	n := newTestNotifier(t, srv.URL, stubQueries{}, st)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		select {
		case <-arrived:
		case <-time.After(5 * time.Second):
		}
		cancel()
	}()
	if err := n.Sync(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal("cancel not reported", err)
	}
	d, ok := st.rows["lark:u1/t1"]
	if !ok || d.Role != "assignee" || d.MessageID != "" {
		t.Fatal("uncertain send not recorded", st.rows)
	}
	if st.cursor != 0 {
		t.Fatal("cursor advanced past a cancelled batch", st.cursor)
	}
}

// An access change on a task (a question to a new participant, a participant
// added) reconciles that task only; an access change on anything else
// (membership, project) still recomputes every Feishu member's work list.
func TestSyncAccessChangeOnTaskReconcilesThatTask(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "x", "expire": 7200,
			"data": map[string]any{"message_id": "om_1"}})
	}))
	defer srv.Close()
	for _, c := range []struct {
		resource string
		mine     int32
	}{{"t1", 0}, {"lark:u9", 1}} {
		var mine atomic.Int32
		st := &memStore{rows: map[string]notify.Delivery{}}
		n, err := New(Config{Tenant: "t", Provider: "lark", AppID: "a", AppSecret: "s", EncryptKey: "k",
			APIBase: srv.URL, AppURL: "http://127.0.0.1:8080/"},
			Deps{Events: stubEvents{kind: record.EventAccessChanged, resource: c.resource},
				Vouch: stubVouch{}, Members: stubMembers{humans: []string{"lark:u1"}}, Tasks: stubTasks{},
				Queries: stubQueries{mine: &mine}, Store: st, Executions: nopExec{}, Reviews: nopReview{}, Questions: nopQuestion{}})
		if err != nil {
			t.Fatal(err)
		}
		if err = n.Sync(context.Background()); err != nil {
			t.Fatal(c.resource, err)
		}
		if got := mine.Load(); got != c.mine {
			t.Fatalf("%s: %d work-list reads, want %d", c.resource, got, c.mine)
		}
		if d, ok := st.rows["lark:u1/t1"]; !ok || d.MessageID != "om_1" || st.cursor != 5 {
			t.Fatalf("%s: t1 not reconciled: %v cursor %d", c.resource, st.rows, st.cursor)
		}
	}
}

func (q stubQueries) ReadForNotification(ctx context.Context, _ string, id string) (taskview.View, error) {
	return q.Read(ctx, "tok:"+"lark:owner", id, taskview.TimelineFilter{Limit: 1})
}

func (*memStore) ClaimOwnerReminder(context.Context, string, string, int64) (bool, error) {
	return true, nil
}
