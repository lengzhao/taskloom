package scenario_test

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lengzhao/pluginkit/build"
	"github.com/lengzhao/taskloom/cap/acceptance"
	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/delivery"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/notify"
	"github.com/lengzhao/taskloom/cap/question"
	"github.com/lengzhao/taskloom/cap/record"
	capsecurity "github.com/lengzhao/taskloom/cap/security"
	"github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/cap/taskview"
	"github.com/lengzhao/taskloom/plugins/notify/lark"
	httptransport "github.com/lengzhao/taskloom/plugins/transport/http"
	"gopkg.in/yaml.v3"
)

// fakeLark is a Feishu open platform that records sent and updated cards,
// and, for topic groups, created chats, member changes and thread replies.
type fakeLark struct {
	mu      sync.Mutex
	failing bool
	next    int
	sent    []larkSent
	updated map[string][]string // message ID -> contents
	chats   []larkChat
	members []larkMembers
	replies []larkReply
}

// larkSent is a message sent to a user (User) or into a chat (Chat).
type larkSent struct{ User, Chat, ID, Content string }

type larkChat struct {
	ID, Name, Type string
	Users          []string
}

type larkMembers struct {
	Chat, Method string
	Users        []string
}

type larkReply struct{ Root, ID, MsgType, Content string }

func (s *fakeLark) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	str := func(k string) string { v, _ := body[k].(string); return v }
	list := func(k string) []string {
		var out []string
		for _, v := range body[k].([]any) {
			out = append(out, v.(string))
		}
		return out
	}
	reply := func(v map[string]any) { _ = json.NewEncoder(w).Encode(v) }
	newID := func(prefix string) string {
		s.next++
		return prefix + strconv.Itoa(s.next)
	}
	const chats, messages = "/open-apis/im/v1/chats", "/open-apis/im/v1/messages"
	switch {
	case r.URL.Path == "/open-apis/bot/v3/info":
		reply(map[string]any{"code": 0, "bot": map[string]any{"open_id": "ou_bot"}})
	case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
		reply(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, messages+"/") && strings.HasSuffix(r.URL.Path, "/reactions"):
		reply(map[string]any{"code": 0})
	case r.Method == http.MethodPost && r.URL.Path == messages:
		if s.failing {
			reply(map[string]any{"code": 230013, "msg": "bot has no availability to this user"})
			return
		}
		id := newID("om_")
		m := larkSent{ID: id, Content: str("content")}
		if r.URL.Query().Get("receive_id_type") == "chat_id" {
			m.Chat = str("receive_id")
		} else {
			m.User = str("receive_id")
		}
		s.sent = append(s.sent, m)
		reply(map[string]any{"code": 0, "data": map[string]any{"message_id": id}})
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, messages+"/") && strings.HasSuffix(r.URL.Path, "/reply"):
		root := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, messages+"/"), "/reply")
		if body["reply_in_thread"] != true {
			reply(map[string]any{"code": 1, "msg": "reply outside the thread"})
			return
		}
		id := newID("om_")
		s.replies = append(s.replies, larkReply{Root: root, ID: id, MsgType: str("msg_type"), Content: str("content")})
		reply(map[string]any{"code": 0, "data": map[string]any{"message_id": id}})
	case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, messages+"/"):
		id := strings.TrimPrefix(r.URL.Path, messages+"/")
		if s.updated == nil {
			s.updated = map[string][]string{}
		}
		s.updated[id] = append(s.updated[id], str("content"))
		reply(map[string]any{"code": 0})
	case r.Method == http.MethodPost && r.URL.Path == chats:
		id := newID("oc_")
		s.chats = append(s.chats, larkChat{ID: id, Name: str("name"), Type: str("group_message_type"), Users: list("user_id_list")})
		reply(map[string]any{"code": 0, "data": map[string]any{"chat_id": id}})
	case strings.HasPrefix(r.URL.Path, chats+"/") && strings.HasSuffix(r.URL.Path, "/members"):
		chat := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, chats+"/"), "/members")
		s.members = append(s.members, larkMembers{Chat: chat, Method: r.Method, Users: list("id_list")})
		reply(map[string]any{"code": 0})
	case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, chats+"/"):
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

func (s *fakeLark) createdChats() []larkChat {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]larkChat(nil), s.chats...)
}

// threadReplies are the replies posted into the topic rooted at root.
func (s *fakeLark) threadReplies(root string) []larkReply {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []larkReply
	for _, r := range s.replies {
		if r.Root == root {
			out = append(out, r)
		}
	}
	return out
}

type notifyFixture struct {
	*fixture
	lark  *fakeLark
	n     *lark.Notifier
	store notify.Store
}

// setupNotify builds the base graph merged with the example Lark overlay and
// the OAuth login node, pointing the overlay at a fake Feishu server.
func setupNotify(t *testing.T) *notifyFixture {
	t.Helper()
	return setupNotifyWith(t, nil)
}

// setupNotifyWith is setupNotify with extra notify-lark config values.
func setupNotifyWith(t *testing.T, extra map[string]any) *notifyFixture {
	t.Helper()
	raw, e := os.ReadFile("../../examples/notify/lark.config.yaml")
	if e != nil {
		t.Fatal(e)
	}
	override := map[string]any{}
	if e = yaml.Unmarshal(raw, &override); e != nil {
		t.Fatal(e)
	}
	// Merged with the OAuth login example, as the overlay says.
	raw, e = os.ReadFile("../../examples/login/oauth.config.yaml")
	if e != nil {
		t.Fatal(e)
	}
	oauth := map[string]any{}
	if e = yaml.Unmarshal(raw, &oauth); e != nil {
		t.Fatal(e)
	}
	override["oauth-login"] = oauth["oauth-login"]
	fake := &fakeLark{}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	node := override["notify-lark"].(map[string]any)
	cfg := node["config"].(map[string]any)
	cfg["tenant"], cfg["apiBase"], cfg["appURL"] = "t", srv.URL, "http://127.0.0.1:8080/"
	for k, v := range extra {
		cfg[k] = v
	}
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
	v, e := f.tasks.Create(f.ctx, token, key, taskcommand.Create{Title: "task " + key, Goal: "goal", Criteria: "criteria"})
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
	reviewed := f.submitted(t, u1, "first-review")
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
	if d, e = f.store.Delivery(f.ctx, "t", "lark:u1", reviewed); e != nil || d.Role != "reviewer" || d.Object != f.lastCommit(t, reviewed).ID || d.MessageID != "" {
		t.Fatal("baseline reviewer object", d, e)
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
	if up := f.lark.updates(sent[1].ID); len(up) != 1 || !strings.Contains(up[0], "任务已取消") {
		t.Fatal("cancelled card not static", up)
	}
	// u2 still takes part: known, with no card left to act on.
	if d, e := f.store.Delivery(f.ctx, "t", "lark:u2", id); e != nil || d.Role != "participant" || d.MessageID != "" {
		t.Fatal("ended waiting not kept as a known participant", d, e)
	}
	f.sync(t)
	if len(f.lark.sends()) != 2 {
		t.Fatal("unexpected push", f.lark.sends())
	}
}

// Someone explicitly added to a task is told once; joining any other way, an
// addition already known at the baseline, a repeated event and the end of a
// waiting push nothing; being removed and added again is a new invitation.
func TestNotifyTellsAnAddedParticipantOnce(t *testing.T) {
	f := setupNotify(t)
	u1 := f.larkUser(t, "lark:u1")
	u2 := f.larkUser(t, "lark:u2")
	join := func(key, id, subject string, present bool) {
		t.Helper()
		if e := f.tasks.SetParticipant(f.ctx, u1, key, taskcommand.Participation{TaskID: id, Subject: subject, Present: present}); e != nil {
			t.Fatal(e)
		}
	}
	// toU2 is what u2 was sent; the owner's own cards are not the subject here.
	toU2 := func() (out []larkSent) {
		for _, c := range f.lark.sends() {
			if c.User == "u2" {
				out = append(out, c)
			}
		}
		return out
	}
	before := f.newTask(t, u1, "before")
	join("old", before, "lark:u2", true)
	f.sync(t) // baseline: the earlier addition is known, not pushed
	if d, e := f.store.Delivery(f.ctx, "t", "lark:u2", before); e != nil || d.Role != "participant" || d.MessageID != "" {
		t.Fatal("baseline did not record the participant", d, e)
	}
	if e := f.comment(u1, "later", before); e != nil {
		t.Fatal(e)
	}
	id := f.newTask(t, u1, "joined")
	join("add", id, "lark:u2", true)
	join("self", id, "lark:u1", true) // adding oneself is nobody's invitation
	f.sync(t)
	sent := f.lark.sends()
	if len(sent) != 1 || sent[0].User != "u2" || !strings.Contains(sent[0].Content, "你被加入了任务") ||
		!strings.Contains(sent[0].Content, "加入人：lark:u1") || strings.Contains(sent[0].Content, "callback") {
		t.Fatal("want one joined note to u2, without buttons", sent)
	}
	// Progress on the task, and adding them again, push nothing more.
	if e := f.comment(u1, "progress", id); e != nil {
		t.Fatal(e)
	}
	join("again", id, "lark:u2", true)
	f.sync(t)
	if len(toU2()) != 1 {
		t.Fatal("told twice", f.lark.sends())
	}
	// A waiting that starts and ends afterwards is not taken for an invitation.
	v, e := f.query.Read(f.ctx, u1, id, taskview.TimelineFilter{})
	if e != nil {
		t.Fatal(e)
	}
	q, e := f.questions().Ask(f.ctx, u1, "ask", question.Ask{TaskID: id, RoundID: v.Position.RoundID, Body: "行吗？", Addressee: "lark:u2"})
	if e != nil {
		t.Fatal(e)
	}
	f.sync(t)
	if _, e = f.questions().Answer(f.ctx, u2, "answer", question.Answer{TaskID: id, QuestionID: q.Questions[0].ID, Body: "行"}); e != nil {
		t.Fatal(e)
	}
	f.sync(t)
	sent = toU2()
	if len(sent) != 2 || !strings.Contains(sent[1].Content, "有人向你提问") {
		t.Fatal("want only the question card after the note", sent)
	}
	// Someone asked into a task joined without an invitation: the question
	// card is all they get, also once it is answered.
	asked := f.newTask(t, u1, "asked")
	if v, e = f.query.Read(f.ctx, u1, asked, taskview.TimelineFilter{}); e != nil {
		t.Fatal(e)
	}
	if q, e = f.questions().Ask(f.ctx, u1, "ask-b", question.Ask{TaskID: asked, RoundID: v.Position.RoundID, Body: "看下？", Addressee: "lark:u2"}); e != nil {
		t.Fatal(e)
	}
	f.sync(t)
	if _, e = f.questions().Answer(f.ctx, u2, "answer-b", question.Answer{TaskID: asked, QuestionID: q.Questions[0].ID, Body: "好"}); e != nil {
		t.Fatal(e)
	}
	f.sync(t)
	if sent = toU2(); len(sent) != 3 || !strings.Contains(sent[2].Content, "有人向你提问") {
		t.Fatal("asked participant got more than the question card", sent)
	}
	// Removed, then added again: a new invitation.
	join("out", id, "lark:u2", false)
	f.sync(t)
	if _, e = f.store.Delivery(f.ctx, "t", "lark:u2", id); !errors.Is(e, fault.ErrNotFound) {
		t.Fatal("removed participant still known", e)
	}
	join("back", id, "lark:u2", true)
	f.sync(t)
	if sent = toU2(); len(sent) != 4 || !strings.Contains(sent[3].Content, "你被加入了任务") {
		t.Fatal("added again not told", sent)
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

// An assignment writes no commit, so whose action it was comes from who made
// the assignment, not from whoever wrote the last commit.
func TestNotifyOwnActionIsWhoAssigned(t *testing.T) {
	f := setupNotify(t)
	u1 := f.larkUser(t, "lark:u1")
	u2 := f.larkUser(t, "lark:u2")
	f.sync(t) // baseline
	// u2 commented last, then u1 assigns the task to u2: u2 must be told.
	given := f.newTask(t, u1, "given")
	if e := f.tasks.SetParticipant(f.ctx, u1, "join-u2", taskcommand.Participation{TaskID: given, Subject: "lark:u2", Present: true}); e != nil {
		t.Fatal(e)
	}
	if e := f.comment(u2, "u2-said", given); e != nil {
		t.Fatal(e)
	}
	f.assign(t, u1, "to-u2", given, "lark:u2")
	// u2 commented last on u1's task, then u1 takes it on themselves: no card.
	taken := f.newTask(t, u1, "taken")
	if e := f.tasks.SetParticipant(f.ctx, u1, "join-u2b", taskcommand.Participation{TaskID: taken, Subject: "lark:u2", Present: true}); e != nil {
		t.Fatal(e)
	}
	if e := f.comment(u2, "u2-said-b", taken); e != nil {
		t.Fatal(e)
	}
	f.assign(t, u1, "self", taken, "lark:u1")
	f.sync(t)
	// u2 gets the assignment card on one task and, having been added by u1
	// to the other, the one-time note of that; u1 gets nothing.
	sent := f.lark.sends()
	all := ""
	for _, c := range sent {
		all += c.User + c.Content
	}
	if len(sent) != 2 || strings.Contains(all, "u1{") || strings.Count(all, "分给你处理") != 1 || strings.Count(all, "你被加入了任务") != 1 {
		t.Fatal("want u2's assignment card and u2's joined note only", sent)
	}
	if d, e := f.store.Delivery(f.ctx, "t", "lark:u1", taken); e != nil || d.MessageID != "" {
		t.Fatal("self-assignment pushed or not recorded", d, e)
	}
	// u1 asks u2 on the task u1 took on; u2's answer hands the work back to
	// u1, which is someone else's write after the self-assignment: u1 is told.
	v, e := f.query.Read(f.ctx, u1, taken, taskview.TimelineFilter{})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.questions().Ask(f.ctx, u1, "u1-asks", question.Ask{TaskID: taken, RoundID: v.Position.RoundID, Body: "哪个版本？", Addressee: "lark:u2"}); e != nil {
		t.Fatal(e)
	}
	f.sync(t)
	if v, e = f.query.Read(f.ctx, u2, taken, taskview.TimelineFilter{}); e != nil || len(v.Questions) != 1 {
		t.Fatal("question not open", e)
	}
	if _, e = f.questions().Answer(f.ctx, u2, "u2-answers", question.Answer{TaskID: taken, QuestionID: v.Questions[0].ID, Body: "v2"}); e != nil {
		t.Fatal(e)
	}
	f.sync(t)
	sent = f.lark.sends()
	if len(sent) != 4 || sent[2].User != "u2" || sent[3].User != "u1" || !strings.Contains(sent[3].Content, "分给你处理") {
		t.Fatal("want u2's question card, then u1's card once the answer hands the work back", sent)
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

const larkEncryptKey = "replace-with-encrypt-key" // examples/notify/lark.config.yaml

// larkPost signs and posts an encrypted callback body the way Feishu does:
// cross-origin and without the workbench request header.
func (f *notifyFixture) larkPost(t *testing.T, plain any, sign func(ts, nonce string, body []byte) string) *httptest.ResponseRecorder {
	t.Helper()
	raw, e := json.Marshal(plain)
	if e != nil {
		t.Fatal(e)
	}
	key := sha256.Sum256([]byte(larkEncryptKey))
	block, _ := aes.NewCipher(key[:])
	pad := aes.BlockSize - len(raw)%aes.BlockSize
	raw = append(raw, bytes.Repeat([]byte{byte(pad)}, pad)...)
	out := make([]byte, aes.BlockSize+len(raw))
	if _, e = rand.Read(out[:aes.BlockSize]); e != nil {
		t.Fatal(e)
	}
	cipher.NewCBCEncrypter(block, out[:aes.BlockSize]).CryptBlocks(out[aes.BlockSize:], raw)
	body, _ := json.Marshal(map[string]string{"encrypt": base64.StdEncoding.EncodeToString(out)})
	ts, nonce := strconv.FormatInt(time.Now().Unix(), 10), "n1"
	if sign == nil {
		sign = func(ts, nonce string, body []byte) string {
			h := sha256.Sum256(append([]byte(ts+nonce+larkEncryptKey), body...))
			return hex.EncodeToString(h[:])
		}
	}
	r := httptest.NewRequest(http.MethodPost, "/v1/integrations/lark/callback", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "https://open.feishu.cn")
	r.Header.Set("X-Lark-Request-Timestamp", ts)
	r.Header.Set("X-Lark-Request-Nonce", nonce)
	r.Header.Set("X-Lark-Signature", sign(ts, nonce, body))
	srv, ok := build.GetByID[*httptransport.Server](f.graph, "http")
	if !ok {
		t.Fatal("http not built")
	}
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, r)
	return w
}

type toast struct{ Type, Content string }

// click posts a card.action.trigger for a button value and returns the toast.
func (f *notifyFixture) click(t *testing.T, eventID, userID, messageID string, value map[string]any, form map[string]any) toast {
	t.Helper()
	w := f.larkPost(t, map[string]any{
		"schema": "2.0",
		"header": map[string]any{"event_id": eventID, "event_type": "card.action.trigger", "app_id": "cli_xxxxxxxxxxxxxxxx"},
		"event": map[string]any{
			"operator": map[string]any{"user_id": userID, "open_id": "ou_" + userID},
			"action":   map[string]any{"tag": "button", "value": value, "form_value": form},
			"context":  map[string]any{"open_message_id": messageID, "open_chat_id": "oc_1"},
		},
	}, nil)
	if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Fatal("callback status", w.Code, w.Body.String())
	}
	var out struct{ Toast toast }
	if e := json.Unmarshal(w.Body.Bytes(), &out); e != nil {
		t.Fatal(e, w.Body.String())
	}
	return out.Toast
}

// buttons extracts the callback values of a sent card, by button name.
func buttons(t *testing.T, content string) map[string]map[string]any {
	t.Helper()
	var card any
	if e := json.Unmarshal([]byte(content), &card); e != nil {
		t.Fatal(e)
	}
	out := map[string]map[string]any{}
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if x["tag"] == "button" {
				for _, b := range x["behaviors"].([]any) {
					if b := b.(map[string]any); b["type"] == "callback" {
						out[x["name"].(string)] = b["value"].(map[string]any)
					}
				}
			}
			for _, c := range x {
				walk(c)
			}
		case []any:
			for _, c := range x {
				walk(c)
			}
		}
	}
	walk(card)
	return out
}

// lastCard is the latest card sent to a Feishu user.
func (f *notifyFixture) lastCard(t *testing.T, user string) larkSent {
	t.Helper()
	sent := f.lark.sends()
	for i := len(sent) - 1; i >= 0; i-- {
		if sent[i].User == user {
			return sent[i]
		}
	}
	t.Fatal("no card for", user, sent)
	return larkSent{}
}

func (f *notifyFixture) lastCommit(t *testing.T, taskID string) commit.Commit {
	t.Helper()
	cs, e := f.commits.List(f.ctx, "t", taskID, 0, 100)
	if e != nil || len(cs) == 0 {
		t.Fatal(cs, e)
	}
	return cs[len(cs)-1]
}

// submitted has the owner's task handled by the owner's Agent up to a result.
func (f *notifyFixture) submitted(t *testing.T, ownerToken, key string) string {
	t.Helper()
	id := f.newTask(t, ownerToken, key)
	f.assign(t, ownerToken, key+"-agent", id, "agent")
	s, e := f.ex.Open(f.ctx, f.agent, key+"-open", execution.Open{TaskID: id, BasisVersion: 1})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.results.Submit(f.ctx, f.agent, key+"-submit", delivery.Submit{TaskID: id, ExecutionID: s.Execution.ID, Body: "result " + key}); e != nil {
		t.Fatal(e)
	}
	return id
}

func (f *notifyFixture) larkAgent(t *testing.T, id, owner string) {
	t.Helper()
	if e := f.security.Create(f.ctx, f.owner, "create-"+id, identity.Principal{Tenant: "t", ID: id, Kind: "agent", OwnerID: owner}); e != nil {
		t.Fatal(e)
	}
}

func TestCallbackAnswersApprovesRejectsAndAssigns(t *testing.T) {
	f := setupNotify(t)
	u1 := f.larkUser(t, "lark:u1")
	f.larkUser(t, "lark:u2")
	f.larkAgent(t, "u1bot", "lark:u1")
	f.sync(t) // baseline

	rejected := f.submitted(t, u1, "rej")
	f.sync(t)
	card := f.lastCard(t, "u1")
	if got := f.click(t, "ev-reject", "u1", card.ID, buttons(t, card.Content)["reject_submit"], map[string]any{"reason": "缺少表头"}); got.Type != "success" {
		t.Fatal("reject", got)
	}
	if c := f.lastCommit(t, rejected); c.Kind != acceptance.KindRejected || c.Author != "lark:u1" || c.Body != "缺少表头" {
		t.Fatal("reject commit", c)
	}

	approved := f.submitted(t, u1, "app")
	f.sync(t)
	card = f.lastCard(t, "u1")
	if got := f.click(t, "ev-approve", "u1", card.ID, buttons(t, card.Content)["approve"], nil); got.Type != "success" {
		t.Fatal("approve", got)
	}
	if c := f.lastCommit(t, approved); c.Kind != acceptance.KindApproved || c.Author != "lark:u1" {
		t.Fatal("approve commit", c)
	}
	count := f.commitCount(t, approved)
	if got := f.click(t, "ev-approve", "u1", card.ID, buttons(t, card.Content)["approve"], nil); got.Type != "success" || f.commitCount(t, approved) != count {
		t.Fatal("replay wrote again", got, f.commitCount(t, approved), count)
	}

	asked := f.newTask(t, u1, "ask")
	f.assign(t, u1, "ask-agent", asked, "agent")
	s, e := f.ex.Open(f.ctx, f.agent, "ask-open", execution.Open{TaskID: asked, BasisVersion: 1})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.questions().Ask(f.ctx, f.agent, "ask", question.Ask{TaskID: asked, RoundID: s.Position.RoundID, Body: "CSV 还是 Excel？", Addressee: "lark:u2"}); e != nil {
		t.Fatal(e)
	}
	f.sync(t)
	card = f.lastCard(t, "u2")
	if got := f.click(t, "ev-answer", "u2", card.ID, buttons(t, card.Content)["answer_submit"], map[string]any{"answer": "CSV"}); got.Type != "success" {
		t.Fatal("answer", got)
	}
	if c := f.lastCommit(t, asked); c.Author != "lark:u2" || c.Body != "CSV" {
		t.Fatal("answer commit", c)
	}

	handed := f.newTask(t, f.owner, "hand")
	f.assign(t, f.owner, "hand-u1", handed, "lark:u1")
	f.sync(t)
	card = f.lastCard(t, "u1")
	if got := f.click(t, "ev-assign", "u1", card.ID, buttons(t, card.Content)["assign_0"], nil); got.Type != "success" {
		t.Fatal("assign", got)
	}
	if v := f.read(t, handed); v.Assignee != "u1bot" {
		t.Fatal("not handed to the Agent", v.Assignee)
	}

	issued, err := f.security.IssueOwnAgent(f.ctx, u1, "issue-u1bot", "u1bot", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	rows, _, err := f.query.List(f.ctx, issued.Secret, taskview.ListFilter{IDs: []string{handed}})
	if err != nil || len(rows) != 1 || rows[0].DelegatedBy != "lark:u1" || rows[0].Task.Owner != "owner" {
		t.Fatal("wrong delegation after card click", rows, err)
	}

	audits, _ := build.GetByID[record.AuditReader](f.graph, "sql")
	list, e := audits.ListAudit(f.ctx, "t", 500)
	if e != nil {
		t.Fatal(e)
	}
	via := map[string]bool{}
	for _, a := range list {
		if a.Reason == "via:lark" {
			via[a.Subject+" "+a.Operation] = true
		}
	}
	for _, want := range []string{"lark:u1 result.review", "lark:u2 commit.append", "lark:u1 execution.assign"} {
		if !via[want] {
			t.Fatal("audit without via:lark", want, via)
		}
	}
}

func TestCallbackRejectsWrongRecipientOrStaleCard(t *testing.T) {
	f := setupNotify(t)
	u1 := f.larkUser(t, "lark:u1")
	f.larkUser(t, "lark:u2")
	f.sync(t)
	id := f.submitted(t, u1, "stale")
	f.sync(t)
	card := f.lastCard(t, "u1")
	approve := buttons(t, card.Content)["approve"]
	count := f.commitCount(t, id)
	if got := f.click(t, "ev-other", "u2", card.ID, approve, nil); got.Type != "error" {
		t.Fatal("another person's click", got)
	}
	if got := f.click(t, "ev-old", "u1", "om_old", approve, nil); got.Type != "error" {
		t.Fatal("old card", got)
	}
	if f.commitCount(t, id) != count {
		t.Fatal("refused click wrote")
	}
}

func TestCallbackConflictAfterTaskChanged(t *testing.T) {
	f := setupNotify(t)
	u1 := f.larkUser(t, "lark:u1")
	f.larkAgent(t, "u1bot", "lark:u1")
	f.sync(t)

	// Reassigned in the workbench, the former assignee no longer waits on the
	// task, so the card's assign button is refused before any command runs.
	handed := f.newTask(t, f.owner, "hand")
	f.assign(t, f.owner, "hand-u1", handed, "lark:u1")
	f.sync(t)
	card := f.lastCard(t, "u1")
	f.assign(t, f.owner, "hand-agent", handed, "agent")
	if got := f.click(t, "ev-assign", "u1", card.ID, buttons(t, card.Content)["assign_0"], nil); got.Type != "warning" || got.Content != "任务已变化，请打开查看" {
		t.Fatal("hand over after reassignment", got)
	}
	if v := f.read(t, handed); v.Assignee != "agent" {
		t.Fatal("stale card reassigned", v.Assignee)
	}

	// The owner's card: the task was cancelled in the workbench.
	v, e := f.tasks.Create(f.ctx, f.owner, "owned", taskcommand.Create{Title: "owned", Goal: "goal", Criteria: "criteria", Owner: "lark:u1"})
	if e != nil {
		t.Fatal(e)
	}
	owned := v.Task.ID
	f.sync(t)
	card = f.lastCard(t, "u1")
	if _, e = f.controls.Cancel(f.ctx, f.owner, "cancel-owned", flow.Cancel{TaskID: owned}); e != nil {
		t.Fatal(e)
	}
	if got := f.click(t, "ev-owned", "u1", card.ID, buttons(t, card.Content)["assign_0"], nil); got.Type != "warning" || got.Content != "任务已变化，请打开查看" {
		t.Fatal("hand over after cancel", got)
	}

	// The reviewer's card goes stale once the task is cancelled in the workbench.
	reviewed := f.submitted(t, u1, "review")
	f.sync(t)
	card = f.lastCard(t, "u1")
	if _, e = f.controls.Cancel(f.ctx, u1, "cancel", flow.Cancel{TaskID: reviewed}); e != nil {
		t.Fatal(e)
	}
	count := f.commitCount(t, reviewed)
	if got := f.click(t, "ev-approve", "u1", card.ID, buttons(t, card.Content)["approve"], nil); got.Type != "warning" {
		t.Fatal("approve after cancel", got)
	}
	if f.commitCount(t, reviewed) != count {
		t.Fatal("stale approval wrote")
	}
}

func TestCallbackRequiresTextForAnswerAndReject(t *testing.T) {
	f := setupNotify(t)
	u1 := f.larkUser(t, "lark:u1")
	f.sync(t)
	id := f.submitted(t, u1, "text")
	f.sync(t)
	card := f.lastCard(t, "u1")
	count := f.commitCount(t, id)
	for _, form := range []map[string]any{nil, {"reason": "  "}} {
		if got := f.click(t, "ev-empty", "u1", card.ID, buttons(t, card.Content)["reject_submit"], form); got.Type != "error" || got.Content != "请先填写内容" {
			t.Fatal("empty reason", got)
		}
	}
	if got := f.click(t, "ev-empty-answer", "u1", card.ID, map[string]any{"a": "answer", "t": id, "q": "q1"}, nil); got.Type != "error" || got.Content != "请先填写内容" {
		t.Fatal("empty answer", got)
	}
	if f.commitCount(t, id) != count {
		t.Fatal("empty text wrote")
	}
}

func TestCallbackUnsignedCardActionRefused(t *testing.T) {
	f := setupNotify(t)
	u1 := f.larkUser(t, "lark:u1")
	f.sync(t)
	id := f.submitted(t, u1, "unsigned")
	f.sync(t)
	card := f.lastCard(t, "u1")
	count := f.commitCount(t, id)
	w := f.larkPost(t, map[string]any{
		"schema": "2.0",
		"header": map[string]any{"event_id": "ev-unsigned", "event_type": "card.action.trigger"},
		"event": map[string]any{
			"operator": map[string]any{"user_id": "u1"},
			"action":   map[string]any{"value": buttons(t, card.Content)["approve"]},
			"context":  map[string]any{"open_message_id": card.ID},
		},
	}, func(string, string, []byte) string { return "" })
	if w.Code != http.StatusUnauthorized || w.Body.Len() != 0 {
		t.Fatal("unsigned card action accepted", w.Code, w.Body.String())
	}
	if f.commitCount(t, id) != count {
		t.Fatal("unsigned card action wrote")
	}
}

func TestCallbackSignatureAndChallenge(t *testing.T) {
	f := setupNotify(t)
	challenge := map[string]any{"type": "url_verification", "challenge": "c-123", "token": "v"}
	w := f.larkPost(t, challenge, func(string, string, []byte) string { return strings.Repeat("0", 64) })
	if w.Code != http.StatusUnauthorized || w.Body.Len() != 0 {
		t.Fatal("bad signature accepted", w.Code, w.Body.String())
	}
	w = f.larkPost(t, challenge, nil)
	var out map[string]string
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil || out["challenge"] != "c-123" {
		t.Fatal("challenge", w.Code, w.Body.String())
	}
	unsigned := func(string, string, []byte) string { return "" }
	w = f.larkPost(t, challenge, unsigned)
	out = nil
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil || out["challenge"] != "c-123" {
		t.Fatal("unsigned challenge", w.Code, w.Body.String())
	}
	w = f.larkPost(t, map[string]any{"schema": "2.0", "header": map[string]any{"event_id": "e", "event_type": "im.message.receive_v1"}}, nil)
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "{}" {
		t.Fatal("other event", w.Code, w.Body.String())
	}
}

// A replaced result or a second question keeps the person in the same role
// but changes what the card acts on: the old card turns static and a new one
// carries the new object.
func TestNotifyRefreshesCardWhenObjectChanges(t *testing.T) {
	f := setupNotify(t)
	u1 := f.larkUser(t, "lark:u1")
	f.larkUser(t, "lark:u2")
	f.sync(t) // baseline

	id := f.newTask(t, u1, "replace")
	f.assign(t, u1, "replace-agent", id, "agent")
	s, e := f.ex.Open(f.ctx, f.agent, "replace-open", execution.Open{TaskID: id, BasisVersion: 1})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.results.Submit(f.ctx, f.agent, "replace-a", delivery.Submit{TaskID: id, ExecutionID: s.Execution.ID, Body: "result A"}); e != nil {
		t.Fatal(e)
	}
	f.sync(t)
	first := f.lastCard(t, "u1")
	if !strings.Contains(first.Content, "result A") {
		t.Fatal("reviewer card A", first)
	}
	b, e := f.results.Submit(f.ctx, f.agent, "replace-b", delivery.Submit{TaskID: id, ExecutionID: s.Execution.ID, Body: "result B"})
	if e != nil {
		t.Fatal(e)
	}
	f.sync(t)
	second := f.lastCard(t, "u1")
	if second.ID == first.ID || !strings.Contains(second.Content, "result B") {
		t.Fatal("no new reviewer card for result B", f.lark.sends())
	}
	if got := buttons(t, second.Content)["approve"]["c"]; got != b.Result.CommitID {
		t.Fatal("approve button does not carry B", got, b.Result.CommitID)
	}
	if up := f.lark.updates(first.ID); len(up) != 1 || !strings.Contains(up[0], "已变化") || strings.Contains(up[0], "callback") {
		t.Fatal("card for A not static", up)
	}
	if d, _ := f.store.Delivery(f.ctx, "t", "lark:u1", id); d.Role != "reviewer" || d.Object != b.Result.CommitID || d.MessageID != second.ID {
		t.Fatal("delivery not moved to B", d)
	}

	// An answer and a follow-up question land inside one poll window: the
	// person still waits as addressee, now on the second question.
	asked := f.newTask(t, u1, "two-questions")
	f.assign(t, u1, "two-agent", asked, "agent")
	s, e = f.ex.Open(f.ctx, f.agent, "two-open", execution.Open{TaskID: asked, BasisVersion: 1})
	if e != nil {
		t.Fatal(e)
	}
	ask := func(key, body string) {
		if _, e := f.questions().Ask(f.ctx, f.agent, key, question.Ask{TaskID: asked, RoundID: s.Position.RoundID, Body: body, Addressee: "lark:u2"}); e != nil {
			t.Fatal(e)
		}
	}
	ask("two-ask-1", "第一个问题")
	f.sync(t)
	q1 := f.lastCard(t, "u2")
	if !strings.Contains(q1.Content, "第一个问题") {
		t.Fatal("first question card", q1)
	}
	if got := f.click(t, "ev-q1", "u2", q1.ID, buttons(t, q1.Content)["answer_submit"], map[string]any{"answer": "一"}); got.Type != "success" {
		t.Fatal("answer", got)
	}
	ask("two-ask-2", "第二个问题")
	f.sync(t)
	q2 := f.lastCard(t, "u2")
	if q2.ID == q1.ID || !strings.Contains(q2.Content, "第二个问题") {
		t.Fatal("no card for the second question", f.lark.sends())
	}
	// Answered, it keeps its question and answer and says so (not 已变化).
	if up := f.lark.updates(q1.ID); len(up) != 1 || !strings.Contains(up[0], "已回答") ||
		!strings.Contains(up[0], "第一个问题") || !strings.Contains(up[0], "的回答：一") || strings.Contains(up[0], "已变化") {
		t.Fatal("first question card not static", up)
	}
}

// A double click (or a re-click after a timeout toast) carries a new event_id,
// so idempotency cannot catch it; the button acts only while the task still
// waits on the person in the card's role.
func TestCallbackAssignOnlyWhileStillWaiting(t *testing.T) {
	f := setupNotify(t)
	f.larkUser(t, "lark:u1")
	f.larkAgent(t, "u1bot", "lark:u1")
	f.sync(t)
	handed := f.newTask(t, f.owner, "double")
	f.assign(t, f.owner, "double-u1", handed, "lark:u1")
	f.sync(t)
	card := f.lastCard(t, "u1")
	button := buttons(t, card.Content)["assign_0"]
	if got := f.click(t, "ev-assign-1", "u1", card.ID, button, nil); got.Type != "success" {
		t.Fatal("first click", got)
	}
	count := f.commitCount(t, handed)
	if got := f.click(t, "ev-assign-2", "u1", card.ID, button, nil); got.Type != "warning" || got.Content != "任务已变化，请打开查看" {
		t.Fatal("second click", got)
	}
	if f.commitCount(t, handed) != count {
		t.Fatal("second click assigned again")
	}
	if v := f.read(t, handed); v.Assignee != "u1bot" {
		t.Fatal("assignee", v.Assignee)
	}
}

// The owner changes the requirement while a person handles the task: the
// handler gets a new card saying so (not swallowed as the card already sent),
// and the old one turns static.
func TestNotifyRequirementUpdatedReachesHandler(t *testing.T) {
	f := setupNotify(t)
	u1 := f.larkUser(t, "lark:u1")
	f.larkUser(t, "lark:u2")
	id := f.newTask(t, u1, "regoal")
	f.sync(t) // baseline
	f.assign(t, u1, "to-u2", id, "lark:u2")
	f.sync(t)
	sent := f.lark.sends()
	if len(sent) != 1 || !strings.Contains(sent[0].Content, "分给你处理") {
		t.Fatal("assignee card", sent)
	}
	v, e := f.query.Read(f.ctx, u1, id, taskview.TimelineFilter{})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.tasks.Edit(f.ctx, u1, "edit", taskcommand.Edit{TaskID: id, Goal: "新的期望结果", Criteria: v.Task.Criteria, BasisVersion: v.Task.BasisVersion}); e != nil {
		t.Fatal(e)
	}
	f.sync(t)
	sent = f.lark.sends()
	if len(sent) != 2 || sent[1].User != "u2" || !strings.Contains(sent[1].Content, "要求已更新") || !strings.Contains(sent[1].Content, "新的期望结果") {
		t.Fatal("requirement card", sent)
	}
	if up := f.lark.updates(sent[0].ID); len(up) != 1 || strings.Contains(up[0], "callback") {
		t.Fatal("old card not static", up)
	}
}
