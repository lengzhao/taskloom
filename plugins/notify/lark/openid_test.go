package lark

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lengzhao/taskloom/cap/catalog"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/notify"
	"github.com/lengzhao/taskloom/cap/question"
)

// The client names people with the configured ID type: DMs, chat creation
// and member changes; chat-addressed calls stay chat_id.
func TestClientOpenIDAddressing(t *testing.T) {
	var mu sync.Mutex
	queries := map[string]string{}
	mux := http.NewServeMux()
	mux.HandleFunc("/open-apis/auth/v3/tenant_access_token/internal", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"tenant_access_token":"tok","expire":7200}`))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		queries[r.Method+" "+r.URL.Path] = r.URL.RawQuery
		mu.Unlock()
		_, _ = w.Write([]byte(`{"code":0,"data":{"chat_id":"oc_1","message_id":"om_1"}}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := newClient(srv.URL, "app", "sec", "open_id", srv.Client())
	ctx := context.Background()
	if _, err := c.send(ctx, "ou_1", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.createChat(ctx, "p", "", []string{"ou_1"}); err != nil {
		t.Fatal(err)
	}
	if err := c.addMembers(ctx, "oc_1", []string{"ou_2"}); err != nil {
		t.Fatal(err)
	}
	if err := c.removeMembers(ctx, "oc_1", []string{"ou_2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.sendToChat(ctx, "oc_1", "text", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{
		"POST /open-apis/im/v1/chats":                "user_id_type=open_id",
		"POST /open-apis/im/v1/chats/oc_1/members":   "member_id_type=open_id",
		"DELETE /open-apis/im/v1/chats/oc_1/members": "member_id_type=open_id",
	} {
		if queries[k] != want {
			t.Errorf("%s ?%s, want ?%s", k, queries[k], want)
		}
	}
	// send and sendToChat share the path; the last one is the chat send.
	if q := queries["POST /open-apis/im/v1/messages"]; q != "receive_id_type=chat_id" {
		t.Errorf("sendToChat ?%s", q)
	}
}

func TestConfigIDType(t *testing.T) {
	c := Config{Tenant: "t", Provider: "lark", AppID: "a", AppSecret: "s", EncryptKey: "k", AppURL: "https://x/v1/app"}
	c.SetDefaults()
	if c.IDType != "user_id" {
		t.Fatalf("default idType %q", c.IDType)
	}
	c.IDType = "open_id"
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.IDType = "union_id"
	if err := c.Validate(); err == nil || err.Error() != "notify/lark: idType must be user_id or open_id" {
		t.Fatalf("bad idType error = %v", err)
	}
}

// With idType open_id every person-naming Feishu call says open_id: the
// group create, member changes and an outsider's DM; the root card and
// the topic card @ the same IDs.
func TestTopicOpenIDAddressing(t *testing.T) {
	e := newTopicEnv(t)
	e.idType = "open_id"
	e.extra = []string{"lark:ou_owner", "lark:ou_u1", "lark:ou_u2", "lark:ou_x1"}
	e.w.projects["p1"] = catalog.Project{ID: "p1", Name: "P1", Owner: "lark:ou_owner", Members: []string{"lark:ou_u1"}}
	e.w.addTask("t1", "p1", 1)
	tk := e.w.tasks["t1"]
	tk.Owner = "lark:ou_owner"
	e.w.tasks["t1"] = tk
	e.w.ask("t1", "q1", "lark:ou_u1")
	e.w.ask("t1", "q2", "lark:ou_x1") // outside the project: DM
	n := e.notifier(t, true, stubEvents{})
	mustSync(t, n)
	creates := e.f.ops("create")
	if len(creates) != 1 || creates[0].Query != "user_id_type=open_id" {
		t.Fatalf("creates %+v", creates)
	}
	var dm *feishuCall
	for _, s := range e.f.ops("send") {
		if s.Target == "ou_x1" {
			dm = &s
		}
	}
	if dm == nil || dm.Query != "receive_id_type=open_id" {
		t.Fatalf("outsider DM %+v", dm)
	}
	mustContain(t, "root card", fmt.Sprint(e.f.ops("send")[0].Body["content"]), `\u003cat id=ou_owner\u003e`)
	mustContain(t, "topic card", fmt.Sprint(e.f.ops("reply")), `\u003cat id=ou_u1\u003e`)

	p := e.w.projects["p1"]
	p.Members = []string{"lark:ou_u2"}
	e.w.projects["p1"] = p
	n.names, n.active = nil, nil
	if _, _, err := n.syncGroup(context.Background(), "p1"); err != nil {
		t.Fatal(err)
	}
	adds, removes := e.f.ops("add"), e.f.ops("remove")
	if len(adds) != 1 || adds[0].Query != "member_id_type=open_id" || len(removes) != 1 || removes[0].Query != "member_id_type=open_id" {
		t.Fatalf("adds %+v removes %+v", adds, removes)
	}
}

// recQuestions records the answers it is given.
type recQuestions struct {
	question.Commands
	mu     sync.Mutex
	tokens []string
	bodies []string
}

func (q *recQuestions) Answer(_ context.Context, token, _ string, in question.Answer) (flow.Ref, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.tokens = append(q.tokens, token)
	q.bodies = append(q.bodies, in.Body)
	return flow.Ref{}, nil
}

// The HTTP callback acts as lark:<operator.open_id> when idType is open_id;
// the long connection does the same.
func TestCallbackOpenIDOperator(t *testing.T) {
	e := newTopicEnv(t)
	e.idType = "open_id"
	rq := &recQuestions{}
	e.questions = rq
	e.st.rows["lark:ou_1/t1"] = notify.Delivery{Tenant: "t", Subject: "lark:ou_1", TaskID: "t1", Role: "addressee", Object: "q1", MessageID: "om1"}
	n := e.notifier(t, false, stubEvents{})
	plain, _ := json.Marshal(map[string]any{
		"schema": "2.0",
		"header": map[string]any{"event_id": "ev1", "event_type": "card.action.trigger"},
		"event": map[string]any{
			"operator": map[string]any{"user_id": "u_other", "open_id": "ou_1"},
			"action":   map[string]any{"value": map[string]any{"a": "answer", "t": "t1", "q": "q1"}, "form_value": map[string]any{"answer": "好"}},
			"context":  map[string]any{"open_message_id": "om1"},
		},
	})
	body, _ := json.Marshal(map[string]string{"encrypt": encrypt(t, "k", plain)})
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	r := httptest.NewRequest(http.MethodPost, "/integrations/lark/callback", bytes.NewReader(body))
	r.Header.Set("X-Lark-Request-Timestamp", ts)
	r.Header.Set("X-Lark-Request-Nonce", "n1")
	r.Header.Set("X-Lark-Signature", sign(ts, "n1", "k", body))
	w := httptest.NewRecorder()
	n.serveCallback(w, r)
	if !strings.Contains(w.Body.String(), toastDone) || len(rq.tokens) != 1 || rq.tokens[0] != "tok:lark:ou_1" {
		t.Fatalf("callback %d %s, answers %v", w.Code, w.Body.String(), rq.tokens)
	}

	ev := sdkEvent()
	ev.Event.Operator.OpenID = "ou_1"
	a, err := actionFromSDK(ev, "open_id")
	if err != nil || a.OperatorID != "ou_1" {
		t.Fatalf("ws action %+v, %v", a, err)
	}
	ev.Event.Operator.OpenID = ""
	if _, err := actionFromSDK(ev, "open_id"); err == nil {
		t.Fatal("missing open_id accepted")
	}
}

// Under idType open_id a subject whose ID is not an open_id (an old
// lark:<user_id> identity) cannot be named to Feishu: it is kept out of new
// groups, and dropped from a saved group without any Feishu call (the same
// person is likely in the group under the new identity), warned once.
func TestTopicOpenIDDropsUnaddressableMember(t *testing.T) {
	e := newTopicEnv(t)
	e.idType = "open_id"
	e.extra = []string{"lark:ou_owner", "lark:ou_u1"}
	e.w.projects["p1"] = catalog.Project{ID: "p1", Name: "P1", Owner: "lark:ou_owner", Members: []string{"lark:u1", "lark:ou_u1"}}
	e.w.projects["p2"] = catalog.Project{ID: "p2", Name: "P2", Owner: "lark:u1", Members: []string{"lark:ou_u1"}}
	e.st.chats = map[string]notify.ProjectChat{"p1": {Tenant: "t", ProjectID: "p1", ChatID: "oc_9", Name: "P1",
		Members: []string{"lark:ou_owner", "lark:u1"}}}
	n := e.notifier(t, true, stubEvents{})
	ctx := context.Background()
	warns := countWarns(t, "unaddressable", func() {
		for range 2 {
			n.names, n.active = nil, nil
			if _, _, err := n.syncGroup(ctx, "p1"); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err := n.syncGroup(ctx, "p2"); err != nil {
			t.Fatal(err)
		}
	})
	if rm := e.f.ops("remove"); len(rm) != 0 {
		t.Fatalf("removes %+v", rm)
	}
	adds := e.f.ops("add")
	if len(adds) != 1 || fmt.Sprint(adds[0].Body["id_list"]) != "[ou_u1]" {
		t.Fatalf("adds %+v", adds)
	}
	if got := e.st.chats["p1"].Members; fmt.Sprint(got) != "[lark:ou_owner lark:ou_u1]" {
		t.Fatalf("saved members %v", got)
	}
	if cr := e.f.ops("create"); len(cr) != 1 || fmt.Sprint(cr[0].Body["user_id_list"]) != "[ou_u1]" {
		t.Fatalf("creates %+v", cr)
	}
	if warns != 1 {
		t.Fatalf("%d warnings", warns)
	}
}

// A click whose operator has no ID of the configured type is refused and
// warned about at most once a minute, with a hint at idType.
func TestCallbackMissingOperatorWarnsRateLimited(t *testing.T) {
	e := newTopicEnv(t)
	e.idType = "open_id"
	n := e.notifier(t, false, stubEvents{})
	a := action{EventID: "ev1", OpenMessageID: "om1", Value: cbValue{A: "answer", T: "t1", Q: "q1"}}
	warns := countWarns(t, "check idType", func() {
		for range 3 {
			if _, toast := n.act(context.Background(), a); toast != toastStale {
				t.Fatalf("toast %q", toast)
			}
		}
		e.clock = e.clock.Add(time.Minute)
		n.act(context.Background(), a)
	})
	if warns != 2 {
		t.Fatalf("%d warnings", warns)
	}
	ev := sdkEvent()
	if _, err := actionFromSDK(ev, "open_id"); !errors.Is(err, errNoOperator) {
		t.Fatalf("ws error %v", err)
	}
}

// An option button answers with its ready answer, without any typed text.
func TestCallbackOptionAnswers(t *testing.T) {
	e := newTopicEnv(t)
	e.idType = "open_id"
	rq := &recQuestions{}
	e.questions = rq
	e.st.rows["lark:ou_1/t1"] = notify.Delivery{Tenant: "t", Subject: "lark:ou_1", TaskID: "t1", Role: "addressee", Object: "q1", MessageID: "om1"}
	n := e.notifier(t, false, stubEvents{})
	a := action{EventID: "ev1", OperatorID: "ou_1", OpenMessageID: "om1", Value: cbValue{A: "answer", T: "t1", Q: "q1", O: "CSV"}}
	if _, toast := n.act(context.Background(), a); toast != toastDone || len(rq.bodies) != 1 || rq.bodies[0] != "CSV" {
		t.Fatalf("toast %q, answers %v", toast, rq.bodies)
	}
}
