package lark

import (
	"context"
	"strconv"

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

func (n *Notifier) taskMenu(ctx context.Context, v taskview.View, root string) []byte {
	names := map[string]string{"": "未分配"}
	name := func(id string) string {
		if s, ok := names[id]; ok {
			return s
		}
		names[id] = n.memberName(ctx, id)
		return names[id]
	}
	status := topicStatus(v, name)
	els := []any{topicMeta(topicInput{Owner: name(v.Task.Owner), Assignee: name(v.Assignee)})}
	for _, w := range menuActions(v) {
		in := n.cardFor(ctx, v.Viewer, w)
		in.Menu = &chat.MenuRef{Root: root, Subject: v.Viewer, Role: string(w.role), Object: w.object}
		if w.role == taskview.ActorAddressee {
			els = append(els, obj{"tag": "div", "text": text("待回答：" + truncate(in.Summary, 80))})
		}
		_, actions := cardActions(in)
		els = append(els, actions...)
	}
	if v.Position.Status == flow.PhaseActive && v.CanWait && v.Wait != nil && n.d.Waits != nil {
		els = append(els, callbackButton("解除等待", "clear_wait", "default", cbValue{A: "clear_wait", T: v.Task.ID, C: strconv.FormatInt(v.WaitVersion, 10), Menu: &chat.MenuRef{Root: root, Subject: v.Viewer}}, false))
	}
	els = append(els, linkButton(n.link(v.Task.ID)))
	return card("["+status+"] "+v.Task.Title, topicTemplate(status), els)
}

func topicHelp(mode, link string) []byte {
	hint, note := "在任务话题里单独发送指令。", "普通回复记为留言。"
	if mode == chat.RepliesMention {
		hint, note = "请在同一条消息中 @机器人 并输入指令，例如 @机器人 /menu。", "@机器人发送普通文字可留言。"
	}
	return card("Taskloom 话题帮助", "blue", []any{
		obj{"tag": "div", "text": text(hint + "\n/menu　查看当前任务和你能执行的操作\n/help　查看使用帮助")},
		obj{"tag": "div", "text": text("指令不会写入任务。" + note + "引用给你的提问通知卡回复可直接回答。")},
		linkButton(link),
	})
}
