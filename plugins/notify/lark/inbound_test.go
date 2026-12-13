package lark

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	larkevent "github.com/larksuite/oapi-sdk-go/v3/event"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"

	"github.com/lengzhao/taskloom/cap/taskcommand"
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
	ev := message("text", `{"text":"@_user_1 记一下"}`, mention("@_user_1", "Taskloom", "ou_bot", "bot"))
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
	if w.Code != http.StatusOK || len(wc.bodies) != 1 || wc.bodies[0] != "tok:lark:u1|记一下" {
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
