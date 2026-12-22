package lark

import (
	"context"
	"slices"
	"strconv"

	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/taskview"
	"github.com/lengzhao/taskloom/runtime/chat"
)

// A question may take priority in the inbox while other actions remain legal.
func menuActions(v taskview.View) []wait {
	if v.Position.Status != flow.PhaseActive {
		return nil
	}
	var out []wait
	if q := questionFor(v, v.Viewer); q != nil {
		out = append(out, wait{role: taskview.ActorAddressee, object: q.ID, view: v})
	}
	if v.CanReview && v.Result != nil {
		out = append(out, wait{role: taskview.ActorReviewer, object: resultOf(v), view: v})
	}
	if v.CanAssign && v.Position.State == flow.StepExecuting {
		switch {
		case v.Assignee == "" && v.InitialAssignment == "any":
			out = append(out, wait{role: taskview.ActorOwner, view: v})
		case v.Assignee == v.Viewer:
			out = append(out, wait{role: taskview.ActorAssignee, object: resultOf(v), view: v})
		}
	}
	return out
}

func taskStatus(v taskview.View) string {
	status := "处理中"
	switch {
	case v.Position.Status == flow.PhaseCompleted:
		status = "已完成"
	case v.Position.Status == flow.PhaseCancelled:
		status = "已取消"
	case len(v.Questions) > 0:
		status = "待回答"
	case v.Wait != nil:
		status = "等待中"
	case v.Position.State == flow.StepAccepting:
		status = "待验收"
	case v.Position.WaitingOnSubtasks:
		status = "等待子任务"
	case v.Assignee == "":
		status = "待分配"
	}
	return status
}

func (n *Notifier) taskMenu(ctx context.Context, v taskview.View, root string) []byte {
	status := taskStatus(v)
	ref := chat.MenuRef{Root: root, Subject: v.Viewer}
	var buttons []obj
	for _, w := range menuActions(v) {
		m := ref
		m.Role, m.Object = string(w.role), w.object
		action := cbValue{A: "show_form", T: v.Task.ID, Menu: &m}
		label := "回答"
		switch w.role {
		case taskview.ActorReviewer:
			buttons = append(buttons, callbackButton("通过", "approve", "primary", cbValue{A: "approve", T: v.Task.ID, C: w.object, Menu: &m}, false))
			label = "退回"
		case taskview.ActorOwner:
			label = "分配"
		case taskview.ActorAssignee:
			if len(n.agentsOf(ctx, v.Viewer)) == 0 {
				continue
			}
			label = "转交"
		}
		buttons = append(buttons, callbackButton(label, "show_"+m.Role, "default", action, false))
	}
	if v.Position.Status == flow.PhaseActive && v.CanClearWait && v.Wait != nil && n.d.Waits != nil {
		buttons = append(buttons, callbackButton("解除等待", "clear_wait", "default", cbValue{A: "clear_wait", T: v.Task.ID, C: strconv.FormatInt(v.WaitVersion, 10), Menu: &ref}, false))
	}
	if v.Position.Status == flow.PhaseActive && v.CanComment {
		buttons = append(buttons, callbackButton("提问", "show_ask", "default", cbValue{A: "show_form", T: v.Task.ID, Menu: &ref}, false))
	}
	buttons = append(buttons, linkButton(n.link(v.Task.ID)))
	var rows []any
	for row := range slices.Chunk(buttons, 4) {
		rows = append(rows, buttonRow(row...))
	}
	return card("["+status+"] "+v.Task.Title, topicTemplate(status), rows)
}

func buttonRow(buttons ...obj) obj {
	var columns []obj
	for _, button := range buttons {
		columns = append(columns, obj{"tag": "column", "width": "auto", "elements": []obj{button}})
	}
	return obj{"tag": "column_set", "flex_mode": "flow", "columns": columns}
}

// A shortcut has no pinned action. A button must still match the exact
// question, result or assignment role that was shown when the menu opened.
func (n *Notifier) menuForm(ctx context.Context, v taskview.View, m chat.MenuRef, shortcut string) []byte {
	if v.Position.Status != flow.PhaseActive {
		return nil
	}
	if shortcut == "/ask" || (shortcut == "" && m.Role == "") {
		if !v.CanComment {
			return nil
		}
		if form := n.askForm(ctx, v, m); form != nil {
			return card("提问 · "+v.Task.Title, "blue", []any{form})
		}
		return nil
	}
	for _, w := range menuActions(v) {
		if shortcut == "/assign" {
			if w.role != taskview.ActorOwner && w.role != taskview.ActorAssignee {
				continue
			}
			m.Role, m.Object = string(w.role), w.object
		}
		if m.Role != string(w.role) || m.Object != w.object {
			continue
		}
		in := n.cardFor(ctx, v.Viewer, w)
		in.Menu = &m
		switch w.role {
		case taskview.ActorReviewer:
			return card("退回修改 · "+v.Task.Title, "orange", []any{rejectForm(in)})
		case taskview.ActorAddressee:
			_, actions := cardActions(in)
			return decisionCard(in.Summary, func(body string) []byte {
				if body != in.Summary {
					actions = append(actions, linkButton(in.Link))
				}
				return card("回答 · "+v.Task.Title, "blue", append([]any{obj{"tag": "div", "text": text(body)}}, actions...))
			})
		default:
			title := "分配"
			if w.role == taskview.ActorAssignee {
				title = "转交"
			}
			_, actions := cardActions(in)
			if len(actions) > 0 {
				return card(title+" · "+v.Task.Title, "blue", actions)
			}
		}
	}
	return nil
}

func topicHelp(mode, link string) []byte {
	hint, note := "在任务话题里单独发送指令。", "普通回复记为留言。"
	if mode == chat.RepliesMention {
		hint, note = "请在同一条消息中 @机器人 并输入指令，例如 @机器人 /menu。", "@机器人发送普通文字可留言。"
	}
	return card("Taskloom 话题帮助", "blue", []any{
		obj{"tag": "div", "text": text(hint + "\n/menu　查看可用操作\n/ask　向人或 Agent 提问\n/assign　分配或转交任务\n/help　查看使用帮助")},
		obj{"tag": "div", "text": text("指令不会写入任务。" + note + "引用给你的提问通知卡回复可直接回答。")},
		linkButton(link),
	})
}

// Keep the shared card small. The workbench has the full searchable directory.
func (n *Notifier) askForm(ctx context.Context, v taskview.View, ref chat.MenuRef) obj {
	members, err := n.d.Members.ListActiveMembers(ctx, n.c.Tenant, az.MemberQuery{})
	if err != nil {
		n.warn("menu members unavailable", v.Task.ID, err)
		return nil
	}
	const limit = 50
	counts := map[string]int{}
	for _, m := range members {
		if m.Subject != v.Viewer {
			counts[m.Name]++
		}
	}
	var first, others []obj
	for _, m := range members {
		if m.Subject == v.Viewer {
			continue
		}
		kind := "人"
		if m.Kind == "agent" {
			kind = "Agent"
		}
		label := m.Subject
		if m.Name != "" && m.Name != m.Subject {
			label = m.Name
			if counts[m.Name] > 1 {
				label += "（" + m.Subject + "）"
			}
		}
		option := obj{"text": text(kind + " · " + label), "value": m.Subject}
		if m.Subject == v.Task.Owner || m.Subject == v.Assignee || m.OwnerID == v.Viewer || slices.Contains(v.Participants, m.Subject) {
			first = append(first, option)
		} else if len(others) <= limit {
			others = append(others, option)
		}
	}
	options := append(first, others...)
	if len(options) == 0 {
		return nil
	}
	hint := "被问者将能查看任务。未答问题会阻止任务完成。"
	if len(options) > limit {
		options = options[:limit]
		hint += "更多成员请打开任务选择。"
	}
	return obj{"tag": "form", "name": "ask_form", "elements": []any{
		obj{"tag": "select_static", "name": "addressee", "placeholder": text("向谁提问（人或 Agent）"), "required": true, "options": options},
		input("question", "输入问题或协助请求"),
		obj{"tag": "div", "text": obj{"tag": "plain_text", "content": hint, "text_size": "notation", "text_color": "grey"}},
		callbackButton("发送提问", "ask_submit", "primary", cbValue{A: "ask", T: v.Task.ID, Menu: &ref}, true),
	}}
}
