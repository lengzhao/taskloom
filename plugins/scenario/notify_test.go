package scenario_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lengzhao/pluginkit/build"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/notify"
	"github.com/lengzhao/taskloom/cap/question"
	capsecurity "github.com/lengzhao/taskloom/cap/security"
	workspace "github.com/lengzhao/taskloom/cap/workspace"
	"github.com/lengzhao/taskloom/plugins/notify/lark"
	"gopkg.in/yaml.v3"
)

// fakeLark is a Feishu open platform that records sent and updated cards.
type fakeLark struct {
	mu      sync.Mutex
	failing bool
	next    int
	sent    []larkSent
	updated map[string][]string // message ID -> contents
}

type larkSent struct{ User, ID, Content string }

func (s *fakeLark) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var body map[string]string
	_ = json.NewDecoder(r.Body).Decode(&body)
	reply := func(v map[string]any) { _ = json.NewEncoder(w).Encode(v) }
	switch {
	case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
		reply(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
	case r.Method == http.MethodPost && r.URL.Path == "/open-apis/im/v1/messages":
		if s.failing {
			reply(map[string]any{"code": 230013, "msg": "bot has no availability to this user"})
			return
		}
		s.next++
		id := "om_" + string(rune('a'+s.next))
		s.sent = append(s.sent, larkSent{User: body["receive_id"], ID: id, Content: body["content"]})
		reply(map[string]any{"code": 0, "data": map[string]any{"message_id": id}})
	case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/open-apis/im/v1/messages/"):
		id := strings.TrimPrefix(r.URL.Path, "/open-apis/im/v1/messages/")
		if s.updated == nil {
			s.updated = map[string][]string{}
		}
		s.updated[id] = append(s.updated[id], body["content"])
		reply(map[string]any{"code": 0})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (s *fakeLark) setFailing(v bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failing = v
}

func (s *fakeLark) sends() []larkSent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]larkSent(nil), s.sent...)
}

func (s *fakeLark) updates(id string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.updated[id]...)
}

type notifyFixture struct {
	*fixture
	lark  *fakeLark
	n     *lark.Notifier
	store notify.Store
}

// setupNotify builds the base graph merged with the example Lark overlay,
// pointing the overlay at a fake Feishu server.
func setupNotify(t *testing.T) *notifyFixture {
	t.Helper()
	raw, e := os.ReadFile("../../examples/notify/lark.config.yaml")
	if e != nil {
		t.Fatal(e)
	}
	override := map[string]any{}
	if e = yaml.Unmarshal(raw, &override); e != nil {
		t.Fatal(e)
	}
	fake := &fakeLark{}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	node := override["notify-lark"].(map[string]any)
	cfg := node["config"].(map[string]any)
	cfg["tenant"], cfg["apiBase"], cfg["appURL"] = "t", srv.URL, "http://127.0.0.1:8080/"
	f := setup(t, override)
	n, ok := build.GetByID[*lark.Notifier](f.graph, "notify-lark")
	if !ok {
		t.Fatal("notifier not built")
	}
	store, _ := build.GetByID[notify.Store](f.graph, "sql")
	return &notifyFixture{fixture: f, lark: fake, n: n, store: store}
}

func (f *notifyFixture) larkUser(t *testing.T, subject string) string {
	t.Helper()
	v, e := f.security.ExternalLogin(f.ctx, capsecurity.ExternalLoginInput{Subject: subject, Name: subject})
	if e != nil {
		t.Fatal(e)
	}
	return v.Secret
}

func (f *notifyFixture) sync(t *testing.T) {
	t.Helper()
	if e := f.n.Sync(f.ctx); e != nil {
		t.Fatal("sync", e)
	}
}

func (f *notifyFixture) cursor(t *testing.T) (int64, bool) {
	t.Helper()
	seq, ok, e := f.store.NotifyCursor(f.ctx, "t")
	if e != nil {
		t.Fatal(e)
	}
	return seq, ok
}

func (f *notifyFixture) newTask(t *testing.T, token, key string) string {
	t.Helper()
	v, e := f.tasks.Create(f.ctx, token, key, workspace.Create{Title: "task " + key, Goal: "goal", Criteria: "criteria"})
	if e != nil {
		t.Fatal(e)
	}
	return v.Task.ID
}

func (f *notifyFixture) assign(t *testing.T, token, key, taskID, subject string) {
	t.Helper()
	if _, e := f.ex.Assign(f.ctx, token, key, execution.Assignment{TaskID: taskID, Subject: subject}); e != nil {
		t.Fatal("assign", subject, e)
	}
}

func TestNotifyFirstRunOnlyBaselines(t *testing.T) {
	f := setupNotify(t)
	u1 := f.larkUser(t, "lark:u1")
	id := f.newTask(t, f.owner, "first")
	f.assign(t, f.owner, "to-u1", id, "lark:u1")
	if _, ok := f.cursor(t); ok {
		t.Fatal("cursor before the first run")
	}
	f.sync(t)
	if s := f.lark.sends(); len(s) != 0 {
		t.Fatal("backlog pushed", s)
	}
	seq, ok := f.cursor(t)
	if !ok || seq == 0 {
		t.Fatal("cursor not set", seq, ok)
	}
	d, e := f.store.Delivery(f.ctx, "t", "lark:u1", id)
	if e != nil || d.Role != "assignee" || d.MessageID != "" {
		t.Fatal("baseline not recorded as known", d, e)
	}
	// A later change that keeps them waiting in the same role pushes nothing.
	if e = f.comment(u1, "chat", id); e != nil {
		t.Fatal(e)
	}
	f.sync(t)
	if s := f.lark.sends(); len(s) != 0 {
		t.Fatal("known task pushed", s)
	}
}

func TestNotifyPushesOncePerRoleAndExpires(t *testing.T) {
	f := setupNotify(t)
	u1 := f.larkUser(t, "lark:u1")
	f.larkUser(t, "lark:u2")
	id := f.newTask(t, u1, "pushed")
	f.sync(t) // baseline
	f.assign(t, u1, "to-u2", id, "lark:u2")
	f.sync(t)
	sent := f.lark.sends()
	if len(sent) != 1 || sent[0].User != "u2" || !strings.Contains(sent[0].Content, "分给你处理") {
		t.Fatal("assignee card", sent)
	}
	first := sent[0].ID
	if d, e := f.store.Delivery(f.ctx, "t", "lark:u2", id); e != nil || d.Role != "assignee" || d.MessageID != first {
		t.Fatal("delivery", d, e)
	}
	if _, e := f.store.Delivery(f.ctx, "t", "lark:u1", id); !errors.Is(e, fault.ErrNotFound) {
		t.Fatal("owner no longer waits, baseline record kept", e)
	}
	f.sync(t)
	if len(f.lark.sends()) != 1 {
		t.Fatal("pushed twice", f.lark.sends())
	}

	// The owner hands the work to an Agent, which asks u2: u2 now waits as addressee.
	f.assign(t, u1, "to-agent", id, "agent")
	s, e := f.ex.Open(f.ctx, f.agent, "open", execution.Open{TaskID: id, BasisVersion: 1})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.questions().Ask(f.ctx, f.agent, "ask", question.Ask{TaskID: id, RoundID: s.Position.RoundID, Body: "CSV 还是 Excel？", Addressee: "lark:u2"}); e != nil {
		t.Fatal(e)
	}
	f.sync(t)
	sent = f.lark.sends()
	if len(sent) != 2 || sent[1].User != "u2" || !strings.Contains(sent[1].Content, "有人向你提问") || !strings.Contains(sent[1].Content, "CSV") {
		t.Fatal("addressee card", sent)
	}
	if up := f.lark.updates(first); len(up) != 1 || !strings.Contains(up[0], "已变化") || strings.Contains(up[0], "callback") {
		t.Fatal("old card not static", up)
	}
	if d, _ := f.store.Delivery(f.ctx, "t", "lark:u2", id); d.Role != "addressee" || d.MessageID != sent[1].ID {
		t.Fatal("delivery not replaced", d)
	}

	if _, e = f.controls.Cancel(f.ctx, u1, "cancel", flow.Cancel{TaskID: id}); e != nil {
		t.Fatal(e)
	}
	f.sync(t)
	if up := f.lark.updates(sent[1].ID); len(up) != 1 || !strings.Contains(up[0], "已处理") {
		t.Fatal("cancelled card not static", up)
	}
	if _, e = f.store.Delivery(f.ctx, "t", "lark:u2", id); !errors.Is(e, fault.ErrNotFound) {
		t.Fatal("record kept", e)
	}
	if len(f.lark.sends()) != 2 {
		t.Fatal("unexpected push", f.lark.sends())
	}
}

func TestNotifySkipsOwnActionsAndNonLarkPeople(t *testing.T) {
	f := setupNotify(t)
	u1 := f.larkUser(t, "lark:u1")
	f.human(t, "worker")
	f.sync(t) // baseline
	mine := f.newTask(t, u1, "mine")
	f.assign(t, u1, "self", mine, "lark:u1")
	other := f.newTask(t, f.owner, "other")
	f.assign(t, f.owner, "to-worker", other, "worker")
	f.sync(t)
	if s := f.lark.sends(); len(s) != 0 {
		t.Fatal("pushed", s)
	}
	if d, e := f.store.Delivery(f.ctx, "t", "lark:u1", mine); e != nil || d.MessageID != "" {
		t.Fatal("own action not recorded as known", d, e)
	}
	if _, e := f.store.Delivery(f.ctx, "t", "worker", other); !errors.Is(e, fault.ErrNotFound) {
		t.Fatal("non-Feishu member recorded", e)
	}
}

func TestNotifyLarkFailureDoesNotRetry(t *testing.T) {
	f := setupNotify(t)
	u1 := f.larkUser(t, "lark:u1")
	f.larkUser(t, "lark:u2")
	id := f.newTask(t, u1, "fail")
	f.sync(t)
	before, _ := f.cursor(t)
	f.lark.setFailing(true)
	f.assign(t, u1, "to-u2", id, "lark:u2")
	f.sync(t)
	after, _ := f.cursor(t)
	if after <= before {
		t.Fatal("cursor not advanced", before, after)
	}
	if d, e := f.store.Delivery(f.ctx, "t", "lark:u2", id); e != nil || d.Role != "assignee" || d.MessageID != "" {
		t.Fatal("failed send not recorded as known", d, e)
	}
	f.lark.setFailing(false)
	if e := f.comment(u1, "nudge", id); e != nil {
		t.Fatal(e)
	}
	f.sync(t)
	if s := f.lark.sends(); len(s) != 0 {
		t.Fatal("retried", s)
	}
}

func TestNotifyStopsForDeactivatedMembers(t *testing.T) {
	f := setupNotify(t)
	u1 := f.larkUser(t, "lark:u1")
	f.larkUser(t, "lark:u2")
	id := f.newTask(t, u1, "inactive")
	f.sync(t)
	f.assign(t, u1, "to-u2", id, "lark:u2")
	if e := f.deactivate(t, "lark:u2"); e != nil {
		t.Fatal(e)
	}
	f.sync(t)
	if s := f.lark.sends(); len(s) != 0 {
		t.Fatal("pushed to an inactive member", s)
	}
}

func TestNotifierRunStops(t *testing.T) {
	f := setupNotify(t)
	done := make(chan error, 1)
	go func() { done <- f.n.Run(context.Background()) }()
	time.Sleep(50 * time.Millisecond)
	if e := f.n.Stop(f.ctx); e != nil {
		t.Fatal(e)
	}
	select {
	case e := <-done:
		if e != nil {
			t.Fatal(e)
		}
	case <-time.After(time.Second):
		t.Fatal("Run did not return")
	}
	if e := f.n.Stop(f.ctx); e != nil {
		t.Fatal("second stop", e)
	}
}
