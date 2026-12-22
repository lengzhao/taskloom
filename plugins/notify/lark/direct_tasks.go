package lark

import (
	"context"
	"fmt"
	"strings"

	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/taskview"
	"github.com/lengzhao/taskloom/runtime/chat"
)

func (n *Notifier) directMenu(subject string) []byte {
	button := func(label, action string) obj { return directButton(label, action, subject, false) }
	rows := []any{
		buttonRow(button("我的任务", "dm_tasks"), button("提问", "dm_ask"), button("待审批", "dm_review")),
	}
	more := []obj{button("查看任务", "dm_browse")}
	if n.d.TaskCreator != nil {
		more = append(more, button("创建任务", "dm_create"))
	}
	if n.d.AgentProfiles != nil {
		more = append(more, button("管理 Agent", "dm_agent"))
	}
	return card("Taskloom · 私聊助手", "blue", append(rows, buttonRow(more...),
		obj{"tag": "div", "text": text("/tasks 查看待办，后加关键词搜索任务\n/task 任务ID 查看详情\n/ask 提问 · /review 审批（可加任务ID）\n/menu 打开菜单。引用通知卡片留言，引用提问通知回答。")}))
}

func (n *Notifier) directCommand(ctx context.Context, in chat.Inbound) bool {
	subject := n.c.Provider + ":" + in.Sender
	cmd, arg := firstWord(in.Text)
	var body []byte
	var err error
	v := cbValue{S: subject}
	cmd = strings.ToLower(cmd)
	switch cmd {
	case "/", "/menu", "/help", "/菜单":
		body = n.directMenu(subject)
	case "/tasks", "/任务":
		v.A = "dm_tasks"
		if arg != "" {
			v.A = "dm_browse"
			v.O = arg
		}
	case "/task", "/查看":
		v.A = "dm_browse"
		if arg != "" {
			v.A = "dm_task"
			v.T = arg
		}
	case "/ask", "/提问":
		v.A, v.T = "dm_ask", arg
	case "/review", "/approve", "/审批", "/验收":
		v.A, v.T = "dm_review", arg
	case "/create", "/agent":
		if arg != "" || cmd == "/create" && n.d.TaskCreator == nil || cmd == "/agent" && n.d.AgentProfiles == nil {
			return false
		}
		v.A = "dm_" + cmd[1:]
	default:
		return false
	}
	if body == nil {
		body, err = n.directView(ctx, v)
	}
	if err != nil {
		n.directNotice(ctx, in, directReadError(v, err))
		return true
	}
	n.replyDirect(ctx, in, body)
	return true
}

func (n *Notifier) replyDirect(ctx context.Context, in chat.Inbound, body []byte) {
	if _, err := n.api.replyTo(ctx, in.MessageID, "interactive", body, false); err != nil {
		n.warn("direct card failed", in.MessageID, err)
		n.directNotice(ctx, in, "卡片发送失败，请稍后重试。")
	}
}

func directReadError(v cbValue, err error) string {
	if v.T != "" {
		return "任务不可见或操作已变化，请用 /tasks 重新选择。"
	}
	if v.O != "" {
		return "无法搜索，请缩短关键词或稍后重试。"
	}
	return directError(err)
}

func (n *Notifier) directView(ctx context.Context, req cbValue) ([]byte, error) {
	if req.T != "" {
		v, err := n.read(ctx, req.S, req.T)
		if err != nil {
			return nil, err
		}
		return n.directTask(ctx, v, req.A), nil
	}
	if req.A == "dm_agent" {
		return n.agentPage(req.S), nil
	}
	token, release, err := n.d.Vouch.Vouch(ctx, n.c.Tenant, req.S, via)
	if err != nil {
		return nil, err
	}
	defer release()
	if req.A == "dm_create" {
		return n.taskForm(ctx, token, req.S)
	}
	f := taskview.ListFilter{Limit: 5, Cursor: req.C, Query: req.O}
	title := "我的待办"
	switch req.A {
	case "dm_tasks":
		f.Mine = true
	case "dm_browse":
		title = "可查看的任务"
	case "dm_ask":
		title = "选择要提问的任务"
		f.Status = flow.PhaseActive
	case "dm_review":
		title = "待我审批"
		f.Status = flow.PhaseActive
		f.Owner = req.S
		f.Reviewable = true
	default:
		return nil, fmt.Errorf("unknown task list")
	}
	rows, next, err := n.d.Queries.List(ctx, token, f)
	if err != nil {
		return nil, err
	}
	return n.inboxCard(req, title, rows, next), nil
}

func (n *Notifier) directTask(ctx context.Context, v taskview.View, action string) []byte {
	ref := chat.MenuRef{DirectTask: v.Task.ID, Subject: v.Viewer}
	if action == "dm_ask" {
		if form := n.menuForm(ctx, v, ref, "/ask"); form != nil {
			return form
		}
	}
	var buttons []obj
	button := func(label, kind string) obj {
		return callbackButton(label, kind, "default", cbValue{A: kind, T: v.Task.ID, S: v.Viewer}, false)
	}
	for _, w := range menuActions(v) {
		var label, kind string
		switch w.role {
		case taskview.ActorReviewer:
			label, kind = "审批", "dm_review"
		case taskview.ActorAddressee:
			label, kind = "回答", "dm_answer"
		default:
			continue
		}
		if action == kind {
			ref.Role, ref.Object = string(w.role), w.object
			in := n.cardFor(ctx, v.Viewer, w)
			in.Menu = &ref
			return renderCard(in)
		}
		buttons = append(buttons, button(label, kind))
	}
	if v.Position.Status == flow.PhaseActive && v.CanComment {
		buttons = append(buttons, button("提问", "dm_ask"))
	}
	buttons = append(buttons, linkButton(n.link(v.Task.ID)))
	status := taskStatus(v)
	rows := []any{}
	if action != "dm_task" {
		msg := "当前没有可执行的操作，请查看任务。"
		if action == "dm_ask" {
			msg = "当前无法提问，请确认任务状态、权限和可选成员。"
		}
		rows = append(rows, obj{"tag": "div", "text": text(msg)})
	}
	rows = append(rows, obj{"tag": "div", "text": text("目标：" + truncate(v.Task.Goal, 500))})
	if v.Task.Criteria != "" {
		rows = append(rows, obj{"tag": "div", "text": text("验收标准：" + truncate(v.Task.Criteria, 300))})
	}
	if v.ResultCommit != nil {
		rows = append(rows, obj{"tag": "div", "text": text("交付：" + truncate(v.ResultCommit.Body, 500))})
	}
	return card("["+status+"] "+v.Task.Title, topicTemplate(status), append(rows, buttonRow(buttons...)))
}
