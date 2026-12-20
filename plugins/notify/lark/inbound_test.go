package lark

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	larkevent "github.com/larksuite/oapi-sdk-go/v3/event"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"

	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/delivery"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/notify"
	"github.com/lengzhao/taskloom/cap/question"
	"github.com/lengzhao/taskloom/cap/security"
	"github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/cap/taskview"
	"github.com/lengzhao/taskloom/runtime/chat"
)

func message(msgType, content string, mentions ...*larkim.MentionEvent) *larkim.P2MessageReceiveV1 {
	return &larkim.P2MessageReceiveV1{
		EventV2Base: &larkevent.EventV2Base{Header: &larkevent.EventHeader{EventID: "ev_m1", EventType: "im.message.receive_v1"}},
		Event: &larkim.P2MessageReceiveV1Data{
			Sender: &larkim.EventSender{SenderType: ptr("user"), SenderId: &larkim.UserId{UserId: ptr("u1"), OpenId: ptr("ou_1")}},
			Message: &larkim.EventMessage{MessageId: ptr("om_msg"), RootId: ptr("om_root"), ParentId: ptr("om_root"),
				ChatId: ptr("oc_1"), ChatType: ptr("group"), MessageType: ptr(msgType), Content: ptr(content), Mentions: mentions},
		},
	}
}

func mention(key, name, openID, kind string) *larkim.MentionEvent {
	return &larkim.MentionEvent{Key: ptr(key), Name: ptr(name), Id: &larkim.UserId{OpenId: ptr(openID)}, MentionedType: ptr(kind)}
}

func TestInboundFromSDK(t *testing.T) {
	ev := message("text", `{"text":"@_user_1 请 @_user_2 看下"}`,
		mention("@_user_1", "Taskloom", "ou_bot", "bot"), mention("@_user_2", "小明", "ou_2", "user"))
	in, ok := inboundFromSDK(ev, "user_id", "ou_bot")
	if !ok || in.MessageID != "om_msg" || in.Sender != "u1" || in.RootID != "om_root" || in.Direct || in.SenderBot ||
		!in.Mentioned || in.Kind != chat.KindText || in.Text != "请 @小明 看下" {
		t.Fatalf("inbound = %+v", in)
	}
	if in, _ = inboundFromSDK(ev, "open_id", "ou_bot"); in.Sender != "ou_1" {
		t.Fatalf("open_id sender = %q", in.Sender)
	}
	// Another bot's @ is not this app's.
	if in, _ = inboundFromSDK(message("text", `{"text":"@_user_1 hi"}`, mention("@_user_1", "别的机器人", "ou_other", "bot")), "user_id", "ou_bot"); in.Mentioned {
		t.Fatal("another bot's @ counted")
	}
	// Bot ID unknown: any bot @ counts.
	if in, _ = inboundFromSDK(message("text", `{"text":"@_user_1 hi"}`, mention("@_user_1", "Taskloom", "ou_bot", "bot")), "user_id", ""); !in.Mentioned || in.Text != "hi" {
		t.Fatalf("unknown bot ID: %+v", in)
	}
	post := `{"title":"进展","content":[[{"tag":"at","user_id":"@_user_1"},{"tag":"text","text":" 第一行"}],[{"tag":"a","text":"链接","href":"https://x"}]]}`
	if in, _ = inboundFromSDK(message("post", post, mention("@_user_1", "Taskloom", "ou_bot", "bot")), "user_id", "ou_bot"); in.Kind != chat.KindText || in.Text != "进展\n第一行\n链接" {
		t.Fatalf("post = %q", in.Text)
	}
	if in, _ = inboundFromSDK(message("image", `{"image_key":"x"}`), "user_id", ""); in.Kind != chat.KindImage {
		t.Fatalf("image kind = %q", in.Kind)
	}
	if in, _ = inboundFromSDK(message("file", `{}`), "user_id", ""); in.Kind != chat.KindFile {
		t.Fatalf("file kind = %q", in.Kind)
	}
	bot := message("text", `{"text":"x"}`)
	bot.Event.Sender.SenderType = ptr("app")
	if in, _ = inboundFromSDK(bot, "user_id", ""); !in.SenderBot {
		t.Fatal("app sender not a bot")
	}
	p2p := message("text", `{"text":"x"}`)
	p2p.Event.Message.ChatType = ptr("p2p")
	if in, _ = inboundFromSDK(p2p, "user_id", ""); !in.Direct {
		t.Fatal("p2p not direct")
	}
	if _, ok = inboundFromSDK(&larkim.P2MessageReceiveV1{}, "user_id", ""); ok {
		t.Fatal("empty event accepted")
	}
}

// worldComments writes a comment commit into the world the mirror reads.
type worldComments struct {
	w      *world
	bodies []string
}

func (c *worldComments) Comment(_ context.Context, token, _ string, in taskcommand.Comment) (taskcommand.Ref, error) {
	c.bodies = append(c.bodies, token+"|"+in.Body)
	c.w.addCommit(in.TaskID, "comment", in.Body)
	cs := c.w.commits[in.TaskID]
	return taskcommand.Ref{TaskID: in.TaskID, CommitID: cs[len(cs)-1].ID}, nil
}

// A reply in a task's topic becomes a comment by its sender, is acknowledged
// with a reaction, and is not mirrored back into the topic.
func TestReplyInTopicBecomesCommentNotEchoed(t *testing.T) {
	e := newTopicEnv(t)
	e.replies = "all"
	wc := &worldComments{w: e.w}
	e.comments = wc
	e.w.addTask("t1", "p1", 1)
	n := e.notifier(t, true, stubEvents{})
	mustTopic(t, n, "t1")
	root := e.st.topics["t1"].RootMessageID
	if !strings.Contains(fmt.Sprint(e.f.ops("send")[0].Body["content"]), "在话题里直接回复即可记到任务") {
		t.Fatal("root card lacks the reply hint")
	}
	ev := message("text", `{"text":"先别动数据库"}`)
	ev.Event.Message.RootId, ev.Event.Message.ParentId = ptr(root), ptr(root)
	n.receive(context.Background(), ev)
	if len(wc.bodies) != 1 || wc.bodies[0] != "tok:lark:u1|先别动数据库" {
		t.Fatalf("comments = %v", wc.bodies)
	}
	if reacts := e.f.ops("react"); len(reacts) != 1 || reacts[0].Target != "om_msg" {
		t.Fatalf("reactions = %+v", reacts)
	}
	before := len(e.f.ops("reply"))
	e.w.addCommit("t1", "comment", "别人的留言")
	mustTopic(t, n, "t1")
	lines := e.f.replyLines()[before:]
	if len(lines) != 1 || !strings.Contains(lines[0], "别人的留言") {
		t.Fatalf("mirrored after reply = %v", lines)
	}
}

// The HTTP callback accepts im.message.receive_v1 like the long connection.
func TestReplyOverHTTPCallback(t *testing.T) {
	e := newTopicEnv(t)
	e.replies = "mention"
	wc := &worldComments{w: e.w}
	e.comments = wc
	e.w.addTask("t1", "p1", 1)
	n := e.notifier(t, true, stubEvents{})
	mustTopic(t, n, "t1")
	root := e.st.topics["t1"].RootMessageID
	ev := message("text", `{"text":"@_user_1 交给 bot001，先排查"}`, mention("@_user_1", "Taskloom", "ou_bot", "bot"))
	ev.Event.Message.RootId, ev.Event.Message.ParentId = ptr(root), ptr(root)
	plain, _ := json.Marshal(map[string]any{"schema": "2.0", "header": ev.EventV2Base.Header, "event": ev.Event})
	body, _ := json.Marshal(map[string]string{"encrypt": encrypt(t, "k", plain)})
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	r := httptest.NewRequest(http.MethodPost, "/integrations/lark/callback", bytes.NewReader(body))
	r.Header.Set("X-Lark-Request-Timestamp", ts)
	r.Header.Set("X-Lark-Request-Nonce", "n1")
	r.Header.Set("X-Lark-Signature", sign(ts, "n1", "k", body))
	w := httptest.NewRecorder()
	n.serveCallback(w, r)
	if w.Code != http.StatusOK || len(wc.bodies) != 1 || wc.bodies[0] != "tok:lark:u1|交给 bot001，先排查" {
		t.Fatalf("callback %d, comments %v", w.Code, wc.bodies)
	}
}

func TestConfigReplies(t *testing.T) {
	c := Config{Tenant: "t", Provider: "lark", AppID: "a", AppSecret: "s", EncryptKey: "k", AppURL: "http://127.0.0.1/"}
	c.SetDefaults()
	if c.Replies != "off" || c.Validate() != nil {
		t.Fatalf("default replies = %q, %v", c.Replies, c.Validate())
	}
	c.Replies = "some"
	if c.Validate() == nil {
		t.Fatal("bad replies accepted")
	}
	c.Replies = "all"
	if _, err := New(c, Deps{Events: stubEvents{}, Vouch: stubVouch{}, Members: namedMembers{}, Tasks: worldTasks{newWorld()},
		Queries: worldQueries{w: newWorld()}, Store: &memStore{}, Executions: nopExec{}, Reviews: nopReview{}, Questions: nopQuestion{}}); err == nil {
		t.Fatal("replies without comments accepted")
	}
	if replyHint("off") != "" || replyHint("mention") == "" {
		t.Fatal("reply hint")
	}
}

func openMenuForm(t *testing.T, n *Notifier, e *topicEnv, c node) node {
	t.Helper()
	walk(c, func(x node) {
		if x["tag"] == "input" || x["tag"] == "form" || x["tag"] == "select_static" {
			t.Fatal("form leaked into menu", x)
		}
	})
	values := callbacks(c)
	if len(values) != 1 || values[0]["a"] != "show_form" {
		t.Fatal(values)
	}
	raw, _ := json.Marshal(values[0])
	a := action{EventID: "open", OpenMessageID: "menu", OperatorID: "other"}
	if err := json.Unmarshal(raw, &a.Value); err != nil {
		t.Fatal(err)
	}
	count := len(e.f.ops("reply"))
	if k, _ := n.act(t.Context(), a); k == chat.ToastSuccess || len(e.f.ops("reply")) != count {
		t.Fatal("another user's form opened")
	}
	a.OperatorID = "u1"
	if k, msg := n.act(t.Context(), a); k != chat.ToastSuccess {
		t.Fatal(k, msg)
	}
	replies := e.f.ops("reply")
	if len(replies) != count+1 || replies[count].Target != a.Value.Menu.Root {
		t.Fatal(replies)
	}
	return parse(t, []byte(replies[count].Body["content"].(string)))
}

func TestTopicMenuAction(t *testing.T) {
	e := newTopicEnv(t)
	wc := &worldComments{w: e.w}
	q := &recQuestions{}
	e.replies, e.comments, e.questions = "mention", wc, q
	e.w.addTask("t1", "p1", 1)
	n := e.notifier(t, true, stubEvents{})
	mustTopic(t, n, "t1")
	e.w.ask("t1", "q1", "lark:u1")
	e.resync(t, n)
	tp := e.st.topics["t1"]
	before := e.st.rows["lark:u1/t1"]
	if before.MessageID == "" {
		t.Fatal("missing original question card")
	}
	count := len(e.f.ops("reply"))
	ev := message("text", `{"text":"@_user_1 /menu"}`, mention("@_user_1", "Taskloom", "ou_bot", "bot"))
	ev.Event.Message.RootId, ev.Event.Message.ParentId, ev.Event.Message.ChatId = ptr(tp.RootMessageID), ptr(before.MessageID), ptr(tp.ChatID)
	n.receive(t.Context(), ev)
	replies := e.f.ops("reply")
	if len(replies) != count+1 || len(wc.bodies) != 0 || len(q.tokens) != 0 || before != e.st.rows["lark:u1/t1"] {
		t.Fatal("menu changed task or delivery", replies)
	}
	r := replies[count]
	if r.Target != tp.RootMessageID || r.Body["msg_type"] != "interactive" || r.Body["reply_in_thread"] != true {
		t.Fatal(r)
	}
	values := callbacks(openMenuForm(t, n, e, parse(t, []byte(r.Body["content"].(string)))))
	if len(values) != 1 {
		t.Fatal(values)
	}
	raw, _ := json.Marshal(values[0])
	a := action{EventID: "click", OpenMessageID: "menu", OperatorID: "other", FormValue: map[string]any{"answer": "ok"}}
	if err := json.Unmarshal(raw, &a.Value); err != nil || a.Value.Menu == nil || a.Value.Q != "q1" {
		t.Fatal(err, a)
	}
	if k, _ := n.act(t.Context(), a); k == chat.ToastSuccess {
		t.Fatal("another user clicked menu")
	}
	a.OperatorID = "u1"
	if k, msg := n.act(t.Context(), a); k != chat.ToastSuccess || len(q.tokens) != 1 || q.tokens[0] != "tok:lark:u1" {
		t.Fatal(k, msg, q.tokens)
	}
	e.w.answer("t1", "q1", "ok")
	e.w.ask("t1", "q2", "lark:u1")
	a.EventID = "stale"
	if k, _ := n.act(t.Context(), a); k == chat.ToastSuccess || len(q.tokens) != 1 {
		t.Fatal("stale question menu")
	}
}

func TestTopicMenuScope(t *testing.T) {
	e := newTopicEnv(t)
	wc := &worldComments{w: e.w}
	e.replies, e.comments = "mention", wc
	e.w.addTask("t1", "p1", 1)
	n := e.notifier(t, true, stubEvents{})
	mustTopic(t, n, "t1")
	tp := e.st.topics["t1"]
	ev := message("text", `{"text":"/menu"}`)
	m := ev.Event.Message
	m.RootId, m.ParentId, m.ChatId = ptr(tp.RootMessageID), ptr(tp.RootMessageID), ptr(tp.ChatID)
	count := len(e.f.ops("reply"))
	n.receive(t.Context(), ev)
	n.chat.Replies = chat.RepliesAll
	m.ChatId = ptr("wrong")
	n.receive(t.Context(), ev)
	m.ChatId = ptr(tp.ChatID)
	ev.Event.Sender.SenderType = ptr("app")
	n.receive(t.Context(), ev)
	ev.Event.Sender.SenderType = ptr("user")
	n.receive(t.Context(), ev)
	replies := e.f.ops("reply")
	if len(replies) != count+1 || len(wc.bodies) != 0 {
		t.Fatal(replies, wc.bodies)
	}
	c := parse(t, []byte(replies[count].Body["content"].(string)))
	if len(callbacks(c)) != 0 || !hasOpenURL(c, n.link("t1")) {
		t.Fatal("expected read-only card", c)
	}
	m.MessageId = ptr("normal")
	m.Content = ptr(`{"text":"/menu is useful"}`)
	n.receive(t.Context(), ev)
	if len(wc.bodies) != 1 || wc.bodies[0] != "tok:lark:u1|/menu is useful" {
		t.Fatal(wc.bodies)
	}
}

func TestTopicMenuDelegate(t *testing.T) {
	e := newTopicEnv(t)
	e.replies, e.comments = "all", &worldComments{w: e.w}
	e.w.addTask("t1", "p1", 1)
	n := e.notifier(t, true, stubEvents{})
	mustTopic(t, n, "t1")
	tp := e.st.topics["t1"]
	e.w.tweak["t1"] = func(v *taskview.View) {
		v.Position.State = flow.StepExecuting
		v.NextActor = taskview.ActorAssignee
		v.ForMe = v.Assignee == v.Viewer
		v.CanAssign = v.ForMe
	}
	x := &topicExec{}
	n.d.Members, n.chat.D.Executions = topicAgents{}, x
	ev := message("text", `{"text":"/menu"}`)
	m := ev.Event.Message
	m.RootId, m.ParentId, m.ChatId = ptr(tp.RootMessageID), ptr(tp.RootMessageID), ptr(tp.ChatID)
	n.receive(t.Context(), ev)
	replies := e.f.ops("reply")
	if len(replies) == 0 {
		t.Fatal("no menu")
	}
	form := openMenuForm(t, n, e, parse(t, []byte(replies[len(replies)-1].Body["content"].(string))))
	checkShortcut(t, n, e, "/assign", form)
	if x.calls != 0 {
		t.Fatal("opening form assigned task")
	}
	values := callbacks(form)
	if len(values) != 1 {
		t.Fatal(values)
	}
	raw, _ := json.Marshal(values[0])
	a := action{EventID: "ev", OpenMessageID: "menu", OperatorID: "u1", FormValue: map[string]any{"assign_pick": "agent:a1", "message": "Check logs"}}
	if err := json.Unmarshal(raw, &a.Value); err != nil || a.Value.Menu == nil {
		t.Fatal(err, a)
	}
	if k, msg := n.act(t.Context(), a); k != chat.ToastSuccess || x.calls != 1 {
		t.Fatal(k, msg, x.calls)
	}
}

func TestCompactMenuPermissions(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "p1", 1)
	e.w.ask("t1", "q1", "lark:u1")
	n := e.notifier(t, true, stubEvents{})
	v, err := n.read(t.Context(), "lark:u1", "t1")
	if err != nil {
		t.Fatal(err)
	}
	v.Task.Goal = "LONG_GOAL"
	v.Result = &delivery.Result{CommitID: "result1"}
	v.ResultCommit = &commit.Commit{Body: "LONG_BODY"}
	v.CanReview = true
	v.Position.State = flow.StepAccepting
	body := string(n.taskMenu(t.Context(), v, "root"))
	mustContain(t, "panel", body, "title t1", "column_set", "打开任务", "回答", "通过", "退回")
	if strings.Contains(body, "能否确认") || strings.Contains(body, "input") || strings.Contains(body, "LONG_") || strings.Contains(body, "<at ") {
		t.Fatal(body)
	}
	if !strings.Contains(string(renderCard(n.cardFor(t.Context(), v.Viewer, wait{role: taskview.ActorReviewer, view: v}))), "LONG_BODY") {
		t.Fatal("notification lost its summary")
	}
	d := notify.Delivery{Role: string(taskview.ActorReviewer), Object: "result1"}
	if ok, _ := n.stillWaiting(t.Context(), v.Viewer, "t1", d); ok {
		t.Fatal("review permitted after permission loss")
	}
	v.CanReview = false
	if actions := menuActions(v); len(actions) != 1 || actions[0].role != taskview.ActorAddressee {
		t.Fatal(actions)
	}
	v.Position.Status = flow.PhaseCompleted
	if len(menuActions(v)) != 0 {
		t.Fatal("terminal task offers actions")
	}
}

func TestTopicHelp(t *testing.T) {
	e := newTopicEnv(t)
	wc := &worldComments{w: e.w}
	e.replies, e.comments = "mention", wc
	e.w.addTask("t1", "p1", 1)
	n := e.notifier(t, true, stubEvents{})
	mustTopic(t, n, "t1")
	tp := e.st.topics["t1"]
	count := len(e.f.ops("reply"))
	ev := message("text", `{"text":"@_user_1 /help"}`, mention("@_user_1", "Taskloom", "ou_bot", "bot"))
	m := ev.Event.Message
	m.RootId, m.ParentId, m.ChatId = ptr(tp.RootMessageID), ptr(tp.RootMessageID), ptr(tp.ChatID)
	n.receive(t.Context(), ev)
	replies := e.f.ops("reply")
	if len(replies) != count+1 || len(wc.bodies) != 0 {
		t.Fatal(replies, wc.bodies)
	}
	body := replies[count].Body["content"].(string)
	mustContain(t, "help", body, "/menu", "/help", "/ask", "/assign", "@机器人", "打开任务")
	if len(callbacks(parse(t, []byte(body)))) != 0 {
		t.Fatal("help has write actions")
	}
}

type menuQuestions struct {
	question.Commands
	asks []question.Ask
}

func (q *menuQuestions) Ask(_ context.Context, token, key string, in question.Ask) (flow.Ref, error) {
	if token != "tok:lark:u1" || key != "lark:ask-"+in.Addressee {
		return flow.Ref{}, fmt.Errorf("wrong actor or request key")
	}
	q.asks = append(q.asks, in)
	return flow.Ref{}, nil
}

func TestTopicMenuAsk(t *testing.T) {
	e := newTopicEnv(t)
	q := &menuQuestions{}
	e.replies, e.comments, e.questions = "mention", &worldComments{w: e.w}, q
	e.inactive["lark:x1"] = true
	e.w.addTask("t1", "p1", 1)
	n := e.notifier(t, true, stubEvents{})
	mustTopic(t, n, "t1")
	tp := e.st.topics["t1"]
	v, err := n.read(t.Context(), "lark:u1", "t1")
	if err != nil {
		t.Fatal(err)
	}
	v.CanComment = true
	e.w.tweak["t1"] = func(v *taskview.View) { v.CanComment = true }
	c := openMenuForm(t, n, e, parse(t, n.taskMenu(t.Context(), v, tp.RootMessageID)))
	checkShortcut(t, n, e, "/ask", c)
	if len(q.asks) != 0 {
		t.Fatal("opening form asked question")
	}
	if !hasInput(c, "question") {
		t.Fatal("missing question input")
	}
	targets := map[string]bool{}
	walk(c, func(x node) {
		if x["name"] == "addressee" {
			for _, option := range x["options"].([]any) {
				targets[option.(node)["value"].(string)] = true
			}
		}
	})
	if len(targets) != 50 || !targets["lark:owner"] || !targets["agent:a1"] || targets["lark:u1"] || targets["lark:x1"] {
		t.Fatal(targets)
	}
	values := callbacks(c)
	if len(values) != 1 || values[0]["a"] != "ask" {
		t.Fatal(values)
	}
	raw, _ := json.Marshal(values[0])
	a := action{EventID: "ev", OperatorID: "u1", OpenMessageID: "menu"}
	if err = json.Unmarshal(raw, &a.Value); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"lark:owner", "agent:a1"} {
		a.EventID = "ask-" + target
		a.FormValue = map[string]any{"addressee": target, "question": " Help? "}
		if k, msg := n.act(t.Context(), a); k != chat.ToastSuccess {
			t.Fatal(k, msg)
		}
	}
	if len(q.asks) != 2 || q.asks[0].Addressee != "lark:owner" || q.asks[1].Addressee != "agent:a1" || q.asks[1].TaskID != "t1" || q.asks[1].Body != "Help?" {
		t.Fatal(q.asks)
	}
	for _, change := range []func(*action){
		func(b *action) { b.OperatorID = "other" },
		func(b *action) { b.FormValue = map[string]any{"question": "hi"} },
		func(b *action) { b.FormValue = map[string]any{"addressee": "agent:a1", "question": "  "} },
		func(b *action) { b.FormValue = map[string]any{"addressee": "lark:u1", "question": "hi"} },
		func(b *action) { b.Value.T = "another" },
	} {
		b := a
		change(&b)
		if k, _ := n.act(t.Context(), b); k == chat.ToastSuccess || len(q.asks) != 2 {
			t.Fatal("unexpected ask", b)
		}
	}
	v.Position.Status = flow.PhaseCompleted
	if n.menuForm(t.Context(), v, chat.MenuRef{Root: tp.RootMessageID, Subject: v.Viewer}, "/ask") != nil {
		t.Fatal("ask after completion")
	}
}

func checkShortcut(t *testing.T, n *Notifier, e *topicEnv, command string, want node) {
	t.Helper()
	tp := e.st.topics["t1"]
	ev := message("text", fmt.Sprintf(`{"text":"@_user_1 %s"}`, command), mention("@_user_1", "Taskloom", "ou_bot", "bot"))
	m := ev.Event.Message
	m.RootId, m.ParentId, m.ChatId, m.MessageId = ptr(tp.RootMessageID), ptr(tp.RootMessageID), ptr(tp.ChatID), ptr("shortcut")
	count := len(e.f.ops("reply"))
	n.receive(t.Context(), ev)
	replies := e.f.ops("reply")
	if len(replies) != count+1 || !reflect.DeepEqual(parse(t, []byte(replies[count].Body["content"].(string))), want) || len(e.comments.(*worldComments).bodies) > 0 {
		t.Fatal("shortcut and button differ", command)
	}
}

func TestMenuRejectPinsResult(t *testing.T) {
	e := newTopicEnv(t)
	e.replies, e.comments = "all", &worldComments{w: e.w}
	e.w.addTask("t1", "p1", 1)
	n := e.notifier(t, true, stubEvents{})
	mustTopic(t, n, "t1")
	root := e.st.topics["t1"].RootMessageID
	result := "current"
	e.w.tweak["t1"] = func(v *taskview.View) {
		v.CanReview = true
		v.Position.State = flow.StepAccepting
		v.Result = &delivery.Result{CommitID: result}
	}
	v, err := n.read(t.Context(), "lark:u1", "t1")
	if err != nil {
		t.Fatal(err)
	}
	menu := parse(t, n.taskMenu(t.Context(), v, root))
	if hasInput(menu, "reason") {
		t.Fatal("inline reject form")
	}
	var a = action{OperatorID: "u1", EventID: "click", OpenMessageID: "menu"}
	for _, value := range callbacks(menu) {
		if value["a"] == "show_form" {
			raw, _ := json.Marshal(value)
			if err := json.Unmarshal(raw, &a.Value); err != nil {
				t.Fatal(err)
			}
		}
	}
	if k, msg := n.act(t.Context(), a); k != chat.ToastSuccess {
		t.Fatal(k, msg)
	}
	replies := e.f.ops("reply")
	form := parse(t, []byte(replies[len(replies)-1].Body["content"].(string)))
	values := callbacks(form)
	if !hasInput(form, "reason") || len(values) != 1 || values[0]["a"] != "reject" || values[0]["c"] != result {
		t.Fatal(form)
	}
	result = "new"
	if k, _ := n.act(t.Context(), a); k == chat.ToastSuccess || len(e.f.ops("reply")) != len(replies) {
		t.Fatal("stale menu opened")
	}
}

type agentRecorder struct{ calls []string }

func (a *agentRecorder) CreateOwnAgentProfile(_ context.Context, token, key, owner string, profile security.AgentProfile) (string, error) {
	a.calls = append(a.calls, strings.Join([]string{token, key, owner, profile.Name, profile.Description, profile.Prompt}, "|"))
	return "agent-123", nil
}

func TestDirectHelp(t *testing.T) {
	e := newTopicEnv(t)
	e.replies, e.comments = "mention", &worldComments{w: e.w}
	n := e.notifier(t, true, stubEvents{})
	a := &agentRecorder{}
	n.d.AgentProfiles, n.d.AgentDirectory = a, a
	ev := message("text", `{"text":"/help"}`)
	m := ev.Event.Message
	m.ChatType, m.ParentId, m.RootId = ptr("p2p"), nil, nil
	n.receive(t.Context(), ev)
	replies := e.f.ops("reply")
	if len(replies) != 1 || len(a.calls) != 0 {
		t.Fatalf("replies=%v writes=%v", replies, a.calls)
	}
	mustContain(t, "direct help", fmt.Sprint(replies[0].Body), "interactive", "我的任务", "管理 Agent", "dm_agent")
}

func TestDirectAgentCreation(t *testing.T) {
	e := newTopicEnv(t)
	e.replies, e.comments = "mention", &worldComments{w: e.w}
	n := e.notifier(t, true, stubEvents{})
	a := &agentRecorder{}
	n.d.AgentProfiles, n.d.AgentDirectory = a, a
	ev := message("text", `{"text":"create 我的 Agent 描述\n第一行\n第二行"}`)
	m := ev.Event.Message
	m.RootId, m.ParentId = nil, nil
	n.receive(t.Context(), ev)
	m.ChatType = ptr("p2p")
	m.ParentId = ptr("quoted")
	n.receive(t.Context(), ev)
	m.ParentId = nil
	ev.Event.Sender.SenderType = ptr("app")
	n.receive(t.Context(), ev)
	ev.Event.Sender.SenderType = ptr("user")
	if len(a.calls) != 0 {
		t.Fatal(a.calls)
	}
	for range 2 {
		n.receive(t.Context(), ev)
	}
	want := "tok:lark:u1|lark:agent:om_msg|lark:u1|我的|Agent 描述|第一行\n第二行"
	if !reflect.DeepEqual(a.calls, []string{want, want}) {
		t.Fatal(a.calls)
	}
	replies := e.f.ops("reply")
	if len(replies) == 0 || !strings.Contains(fmt.Sprint(replies[len(replies)-1].Body), "agent-123") {
		t.Fatal(replies)
	}
}

func (a *agentRecorder) OwnAgents(context.Context, string) ([]az.DirectoryMember, error) {
	return []az.DirectoryMember{{Subject: "agent-123", Name: "我的", Active: true, DescriptionVersion: 3}, {Name: "停用"}}, nil
}
func (a *agentRecorder) AgentPrompt(context.Context, string, string) (az.AgentPrompt, error) {
	return az.AgentPrompt{PromptVersion: 5}, nil
}
func (a *agentRecorder) SetDescription(_ context.Context, token, key, id, value string, v int64) error {
	a.calls = append(a.calls, fmt.Sprintf("description %s %s %d", id, value, v))
	return nil
}
func (a *agentRecorder) SetPrompt(_ context.Context, token, key, id, value string, v int64) error {
	a.calls = append(a.calls, fmt.Sprintf("prompt %s %s %d", id, value, v))
	return nil
}
func TestAgentEdits(t *testing.T) {
	a := &agentRecorder{}
	n := Notifier{d: Deps{Vouch: stubVouch{}, AgentProfiles: a, AgentDirectory: a}}
	for _, s := range []string{"create 无描述\n不能公开", "prompt 停用 x", "description 不存在 x", "prompt 我的", "description 我的 新 描述", "prompt agent-123\n第一行\n第二行"} {
		n.agentCommand(t.Context(), chat.Inbound{Text: s, Sender: "u1", MessageID: s})
	}
	if !reflect.DeepEqual(a.calls, []string{"description agent-123 新 描述 3", "prompt agent-123 第一行\n第二行 5"}) {
		t.Fatal(a.calls)
	}
}
