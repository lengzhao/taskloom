package lark

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/lengzhao/taskloom/cap/acceptance"
	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/delivery"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/question"
	"github.com/lengzhao/taskloom/cap/taskview"
	"github.com/lengzhao/taskloom/runtime/chat"
)

type directQuestions struct {
	menuQuestions
	answers []question.Answer
}

func (q *directQuestions) Answer(_ context.Context, token, key string, in question.Answer) (flow.Ref, error) {
	q.answers = append(q.answers, in)
	return flow.Ref{}, nil
}

type directReviews struct{ calls []acceptance.Decision }

func (r *directReviews) Review(_ context.Context, token, key string, in acceptance.Decision) (flow.Ref, error) {
	if token != "tok:lark:u1" || key == "" {
		return flow.Ref{}, fmt.Errorf("wrong actor or event")
	}
	r.calls = append(r.calls, in)
	return flow.Ref{}, nil
}

func TestDirectTaskShortcuts(t *testing.T) {
	e := newTopicEnv(t)
	comments := &worldComments{w: e.w}
	questions := &directQuestions{}
	e.replies, e.comments, e.questions = "mention", comments, questions
	e.w.addTask("t1", "p1", 1)
	result := "v1"
	e.w.tweak["t1"] = func(v *taskview.View) {
		v.CanComment, v.CanReview = true, true
		v.Position.State = flow.StepAccepting
		v.Result = &delivery.Result{CommitID: result}
		v.ResultCommit = &commit.Commit{ID: result, Body: "验收材料"}
	}
	n := e.notifier(t, false, stubEvents{})
	reviews := &directReviews{}
	n.chat.D.Reviews = reviews
	command := func(cmd string) node {
		t.Helper()
		before := len(e.f.ops("reply"))
		ev := message("text", fmt.Sprintf(`{"text":%q}`, cmd))
		m := ev.Event.Message
		m.ChatType, m.ParentId, m.RootId = ptr("p2p"), nil, nil
		n.receive(t.Context(), ev)
		replies := e.f.ops("reply")
		if len(replies) != before+1 {
			t.Fatal(cmd, replies)
		}
		return parse(t, []byte(replies[before].Body["content"].(string)))
	}
	click := func(card node, kind string) action {
		t.Helper()
		for _, value := range callbacks(card) {
			if value["a"] != kind {
				continue
			}
			raw, _ := json.Marshal(value)
			a := action{OperatorID: "u1", EventID: "event-" + kind, OpenMessageID: "card"}
			if err := json.Unmarshal(raw, &a.Value); err != nil {
				t.Fatal(err)
			}
			return a
		}
		t.Fatalf("missing %s: %v", kind, card)
		return action{}
	}
	for _, cmd := range []string{"你好", "/", "/menu", "/help"} {
		mustContain(t, cmd, fmt.Sprint(command(cmd)), "dm_tasks", "dm_browse", "dm_ask", "dm_review")
	}
	for cmd, title := range map[string]string{"/tasks": "我的待办", "/task": "可查看的任务", "/tasks 关键词": "可查看的任务", "/ask": "选择要提问", "/审批": "待我审批"} {
		mustContain(t, cmd, fmt.Sprint(command(cmd)), title)
	}
	detail := command("/task t1")
	mustContain(t, "detail", fmt.Sprint(detail), "title t1", "验收材料", "dm_review", "dm_ask")
	open := click(detail, "dm_ask")
	if k, msg := n.act(t.Context(), open); k != chat.ToastSuccess {
		t.Fatal(msg)
	}
	mustContain(t, "DM form", fmt.Sprint(e.f.ops("send")), "ask_form")
	ask := click(command("/Ask t1"), "ask")
	ask.EventID = "ask-agent:a1"
	ask.FormValue = map[string]any{"addressee": "agent:a1", "question": "请确认"}
	review := command("/approve t1")
	mustContain(t, "approval", fmt.Sprint(review), "验收材料", "通过", "退回")
	approve, reject := click(review, "approve"), click(review, "reject")
	if len(comments.bodies)+len(reviews.calls)+len(questions.asks) != 0 {
		t.Fatal("shortcut executed a write")
	}
	for _, a := range []action{open, ask, approve, reject} {
		bad := a
		bad.OperatorID = "u2"
		if k, _ := n.act(t.Context(), bad); k == chat.ToastSuccess {
			t.Fatal("forwarded card accepted")
		}
		bad = a
		bad.Value.T = "other"
		if bad.Value.Menu != nil {
			if k, _ := n.act(t.Context(), bad); k == chat.ToastSuccess {
				t.Fatal("task mismatch")
			}
		}
	}
	if k, msg := n.act(t.Context(), ask); k != chat.ToastSuccess || len(questions.asks) != 1 {
		t.Fatal(msg)
	}
	if k, _ := n.act(t.Context(), reject); k == chat.ToastSuccess {
		t.Fatal("empty reason accepted")
	}
	reject.FormValue = map[string]any{"reason": "缺测试"}
	result = "v2"
	for _, a := range []action{approve, reject} {
		if k, _ := n.act(t.Context(), a); k == chat.ToastSuccess {
			t.Fatal("obsolete result accepted")
		}
	}
	if len(reviews.calls) != 0 {
		t.Fatal(reviews.calls)
	}
	result = "v1"
	changed := approve
	changed.Value.C = "other"
	if k, _ := n.act(t.Context(), changed); k == chat.ToastSuccess {
		t.Fatal("changed commit accepted")
	}
	for _, a := range []action{approve, reject} {
		if k, msg := n.act(t.Context(), a); k != chat.ToastSuccess {
			t.Fatal(msg)
		}
	}
	if len(reviews.calls) != 2 || reviews.calls[0].Verdict.Outcome != acceptance.OutcomeApproved || reviews.calls[1].Verdict.Reason != "缺测试" {
		t.Fatal(reviews.calls)
	}
	e.w.tweak["t1"] = func(v *taskview.View) { v.CanComment = true }
	if k, _ := n.act(t.Context(), approve); k == chat.ToastSuccess || len(reviews.calls) != 2 {
		t.Fatal("repeated approval accepted after review")
	}
	e.w.ask("t1", "q1", "lark:u1")
	answer := click(command("/task t1"), "dm_answer")
	if k, msg := n.act(t.Context(), answer); k != chat.ToastSuccess {
		t.Fatal(msg)
	}
	sent := e.f.ops("send")
	form := parse(t, []byte(sent[len(sent)-1].Body["content"].(string)))
	submit := click(form, "answer")
	submit.FormValue = map[string]any{"answer": "已确认"}
	if k, msg := n.act(t.Context(), submit); k != chat.ToastSuccess || len(questions.answers) != 1 || questions.answers[0].QuestionID != "q1" {
		t.Fatal(msg)
	}
	delete(e.w.questions, "t1")
	if k, _ := n.act(t.Context(), submit); k == chat.ToastSuccess || len(questions.answers) != 1 {
		t.Fatal("old answer accepted")
	}
	n.chat.Replies = chat.RepliesOff
	if k, _ := n.act(t.Context(), approve); k == chat.ToastSuccess {
		t.Fatal("replies disabled")
	}
}

func TestNativeBotMenuHTTP(t *testing.T) {
	e := newTopicEnv(t)
	e.replies, e.comments, e.idType = "all", &worldComments{w: e.w}, "open_id"
	n := e.notifier(t, false, stubEvents{})
	send := func(key string) {
		plain := []byte(fmt.Sprintf(`{"schema":"2.0","header":{"event_type":"application.bot.menu_v6","event_id":"id"},"event":{"operator":{"operator_id":{"open_id":"ou_user","user_id":"user"}},"event_key":%q}}`, key))
		body, _ := json.Marshal(map[string]string{"encrypt": encrypt(t, "k", plain)})
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		r := httptest.NewRequest(http.MethodPost, "/integrations/lark/callback", bytes.NewReader(body))
		r.Header.Set("X-Lark-Request-Timestamp", ts)
		r.Header.Set("X-Lark-Request-Nonce", "n1")
		r.Header.Set("X-Lark-Signature", sign(ts, "n1", "k", body))
		w := httptest.NewRecorder()
		n.serveCallback(w, r)
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
	}
	send("dm_menu")
	send("dm_review")
	send("unknown")
	n.chat.Replies = chat.RepliesOff
	send("dm_ask")
	sent := e.f.ops("send")
	if len(sent) != 2 {
		t.Fatal(sent)
	}
	mustContain(t, "menu", fmt.Sprint(sent[0].Body), "lark:ou_user", "dm_ask")
	mustContain(t, "review", fmt.Sprint(sent[1].Body), "待我审批")
}

type dmPages struct {
	NotificationQueries
	filters []taskview.ListFilter
}

func (q *dmPages) List(_ context.Context, token string, f taskview.ListFilter) ([]taskview.Summary, string, error) {
	if token != "tok:lark:u1" {
		return nil, "", fmt.Errorf("wrong viewer")
	}
	q.filters = append(q.filters, f)
	if f.Cursor != "" {
		return nil, "", nil
	}
	return nil, "next", nil
}

func TestDirectNextPageKeepsFilter(t *testing.T) {
	e := newTopicEnv(t)
	e.replies, e.comments = "mention", &worldComments{w: e.w}
	n := e.notifier(t, false, stubEvents{})
	pages := &dmPages{NotificationQueries: n.d.Queries}
	n.d.Queries = pages
	for _, req := range []cbValue{{A: "dm_review", S: "lark:u1"}, {A: "dm_browse", S: "lark:u1", O: "关键 字"}} {
		pages.filters = nil
		body, err := n.directView(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		values := callbacks(parse(t, body))
		if len(values) != 1 {
			t.Fatal(values)
		}
		raw, _ := json.Marshal(values[0])
		a := action{OperatorID: "u1", EventID: "next", OpenMessageID: "menu"}
		if err := json.Unmarshal(raw, &a.Value); err != nil {
			t.Fatal(err)
		}
		if k, msg := n.act(t.Context(), a); k != chat.ToastSuccess || len(pages.filters) != 2 {
			t.Fatal(k, msg)
		}
		next := pages.filters[1]
		if next.Cursor != "next" || next.Limit != 5 || next.Query != req.O || next.Reviewable != (req.A == "dm_review") || next.Reviewable && next.Owner != req.S {
			t.Fatal(next)
		}
	}
}
