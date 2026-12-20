package lark

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/lengzhao/taskloom/cap/catalog"
	"github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/runtime/chat"
)

type directRecorder struct {
	projects []catalog.Project
	calls    []string
}

func (r *directRecorder) Projects(context.Context, string) ([]catalog.Project, error) {
	return r.projects, nil
}
func (r *directRecorder) Create(_ context.Context, token, key string, in taskcommand.Create) (taskcommand.Ref, error) {
	r.calls = append(r.calls, strings.Join([]string{token, key, in.ProjectID, in.Title, in.Goal, in.Criteria, in.Assignee, in.Owner}, "|"))
	return taskcommand.Ref{TaskID: "task-123"}, nil
}

func TestDirectTaskCards(t *testing.T) {
	e := newTopicEnv(t)
	e.replies, e.comments = "mention", &worldComments{w: e.w}
	n := e.notifier(t, false, stubEvents{})
	r := &directRecorder{projects: []catalog.Project{
		{ID: "p", Name: "我的项目", Owner: "lark:u1"},
		{ID: "x", Name: "已归档", Owner: "lark:u1", Archived: true},
		{ID: "y", Name: "其他项目", Owner: "lark:u2"},
	}}
	n.d.TaskCreator, n.d.ProjectList, n.d.Viewer = r, r, &chatViewer{}
	ctx := t.Context()
	for _, cmd := range []string{"/help", "/create", "/tasks"} {
		ev := message("text", fmt.Sprintf(`{"text":"%s"}`, cmd))
		m := ev.Event.Message
		m.ChatType, m.ParentId, m.RootId = ptr("p2p"), nil, nil
		n.receive(ctx, ev)
	}
	replies := e.f.ops("reply")
	if len(replies) != 3 {
		t.Fatal(replies)
	}
	mustContain(t, "menu", fmt.Sprint(replies[0].Body), "创建任务", "dm_create", "我的任务")
	mustContain(t, "inbox", fmt.Sprint(replies[2].Body), "全部待办", "owner=me")
	a := action{OperatorID: "u2", OpenMessageID: "card", EventID: "event", Value: cbValue{A: "dm_create", S: "lark:u1"}}
	if kind, _ := n.act(ctx, a); kind != chat.ToastError || len(e.f.ops("send")) != 0 {
		t.Fatal("forwarded menu accepted")
	}
	a.OperatorID = "u1"
	if kind, msg := n.act(ctx, a); kind != chat.ToastSuccess {
		t.Fatal(msg)
	}
	form := fmt.Sprint(e.f.ops("send")[0].Body)
	mustContain(t, "form", form, "我的项目", "dm_submit", "criteria", "assignee")
	if strings.Contains(form, "已归档") || strings.Contains(form, "其他项目") {
		t.Fatal(form)
	}
	a.Value.A = "dm_submit"
	if kind, _ := n.act(ctx, a); kind != chat.ToastError || len(r.calls) > 0 {
		t.Fatal("empty form accepted")
	}
	a.FormValue = map[string]any{"title": " 测试 ", "goal": "目标", "criteria": "标准", "assignee": "lark:u2", "project": "p"}
	for _, event := range []string{"click1", "click2"} {
		a.EventID = event
		if kind, msg := n.act(ctx, a); kind != chat.ToastSuccess {
			t.Fatal(msg)
		}
	}
	if len(r.calls) != 2 || r.calls[0] != r.calls[1] || r.calls[0] != "tok:lark:u1|lark:dm_submit:card|p|测试|目标|标准|lark:u2|" {
		t.Fatal(r.calls)
	}
	updates := e.f.ops("update")
	if len(updates) != 2 || updates[0].Target != "card" {
		t.Fatal(updates)
	}
	mustContain(t, "receipt", fmt.Sprint(updates[0].Body), "任务已创建", "#/task/task-123")
	e.f.fail = func(c feishuCall, _ int) int {
		if c.Op == "update" {
			return 123
		}
		return 0
	}
	if kind, _ := n.act(ctx, a); kind != chat.ToastWarning {
		t.Fatal(kind)
	}
	r.projects = nil
	body, err := n.directPage(ctx, "lark:u1", "dm_create")
	if err != nil || !strings.Contains(string(body), "暂无可用项目") {
		t.Fatal(err, string(body))
	}
	n.chat.Replies = chat.RepliesOff
	if kind, _ := n.act(ctx, a); kind != chat.ToastError || len(r.calls) != 3 {
		t.Fatal("stale submit accepted")
	}
}

func TestDirectAgentCard(t *testing.T) {
	e := newTopicEnv(t)
	e.replies, e.comments = "mention", &worldComments{w: e.w}
	n := e.notifier(t, false, stubEvents{})
	r := &agentRecorder{}
	n.d.AgentProfiles, n.d.AgentDirectory = r, r
	a := action{OperatorID: "u1", OpenMessageID: "form", EventID: "event", Value: cbValue{A: "dm_agent", S: "lark:u1"}}
	if kind, msg := n.act(t.Context(), a); kind != chat.ToastSuccess {
		t.Fatal(msg)
	}
	mustContain(t, "agent", fmt.Sprint(e.f.ops("send")[0].Body), "dm_agent_submit", "description", "prompt")
	a.Value.A = "dm_agent_submit"
	a.FormValue = map[string]any{"name": "助手", "description": "测试", "prompt": "私密内容"}
	if kind, msg := n.act(t.Context(), a); kind != chat.ToastSuccess {
		t.Fatal(msg)
	}
	if len(r.calls) != 1 || strings.Contains(fmt.Sprint(e.f.ops("update")), "私密内容") {
		t.Fatal("invalid receipt")
	}
}
