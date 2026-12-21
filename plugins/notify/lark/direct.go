package lark

import (
	"context"
	"errors"
	"fmt"
	"strings"

	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/catalog"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/security"
	"github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/cap/taskview"
	"github.com/lengzhao/taskloom/runtime/chat"
)

type TaskCreator interface {
	Create(context.Context, string, string, taskcommand.Create) (taskcommand.Ref, error)
}
type ProjectList interface {
	Projects(context.Context, string) ([]catalog.Project, error)
}

func directButton(label, action, subject string, submit bool) obj {
	kind := "default"
	if submit || action == "dm_create" {
		kind = "primary"
	}
	return callbackButton(label, action, kind, cbValue{A: action, S: subject}, submit)
}

func pageButton(label, url string) obj {
	b := linkButton(url)
	b["text"] = text(label)
	return b
}

func taskTextArea(name, placeholder string, required bool, rows int) obj {
	return obj{"tag": "input", "name": name, "placeholder": text(placeholder), "required": required,
		"input_type": "multiline_text", "width": "fill", "rows": rows, "auto_resize": true, "max_rows": 10}
}

func optionalInput(name, label string) obj {
	b := input(name, label)
	b["required"] = false
	return b
}

func (n *Notifier) directCommand(ctx context.Context, in chat.Inbound) bool {
	subject := n.c.Provider + ":" + in.Sender
	var body []byte
	switch in.Text {
	case "/help":
		var buttons []obj
		if n.d.TaskCreator != nil {
			buttons = append(buttons, directButton("创建任务", "dm_create", subject, false))
		}
		buttons = append(buttons, directButton("我的任务", "dm_tasks", subject, false))
		if n.d.AgentProfiles != nil {
			buttons = append(buttons, directButton("管理 Agent", "dm_agent", subject, false))
		}
		body = card("Taskloom · 私聊助手", "blue", []any{
			buttonRow(buttons...),
			obj{"tag": "div", "text": obj{"tag": "plain_text", "text_size": "notation", "text_color": "grey", "content": "引用任务卡片留言，引用提问卡片回答。"}},
		})
	case "/tasks", "/create", "/agent":
		if in.Text == "/create" && n.d.TaskCreator == nil || in.Text == "/agent" && n.d.AgentProfiles == nil {
			return false
		}
		var err error
		body, err = n.directPage(ctx, subject, "dm_"+in.Text[1:])
		if err != nil {
			n.directNotice(ctx, in, directError(err))
			return true
		}
	default:
		return false
	}
	if _, err := n.api.replyTo(ctx, in.MessageID, "interactive", body, false); err != nil {
		n.warn("direct card failed", in.MessageID, err)
		n.directNotice(ctx, in, "卡片发送失败，请稍后重试。")
	}
	return true
}

func (n *Notifier) directNotice(ctx context.Context, in chat.Inbound, msg string) {
	if err := n.chat.Port.Notice(ctx, in, msg); err != nil {
		n.warn("direct notice failed", in.MessageID, err)
	}
}

func (n *Notifier) directPage(ctx context.Context, subject, action string) ([]byte, error) {
	if action == "dm_agent" {
		return card("我的 Agent", "blue", []any{
			obj{"tag": "form", "name": "new_agent", "elements": []any{
				input("name", "Agent 名称"), input("description", "成员可见的描述"), optionalInput("prompt", "角色 Prompt（选填）"),
				directButton("创建 Agent", "dm_agent_submit", subject, true),
			}},
			pageButton("管理已有 Agent", n.c.AppURL+"#/agent-setup"),
			obj{"tag": "div", "text": text("也可发送文字指令：\n" + agentHelp)},
		}), nil
	}
	token, release, err := n.d.Vouch.Vouch(ctx, n.c.Tenant, subject, via)
	if err != nil {
		return nil, err
	}
	defer release()
	if action == "dm_create" {
		return n.taskForm(ctx, token, subject)
	}
	rows, next, err := n.d.Queries.List(ctx, token, taskview.ListFilter{Mine: true, Limit: 5})
	if err != nil {
		return nil, err
	}
	return n.inboxCard(rows, next != ""), nil
}

func inboxAction(row taskview.Summary) string {
	if row.ForMe {
		switch row.NextActor {
		case taskview.ActorReviewer:
			return "去验收"
		case taskview.ActorOwner:
			return "去分配"
		case taskview.ActorAddressee:
			return "去回答"
		case taskview.ActorAssignee:
			return "去处理"
		}
	}
	if row.Position.WaitingOnSubtasks {
		return "看进度"
	}
	return "查看"
}

func (n *Notifier) inboxCard(rows []taskview.Summary, more bool) []byte {
	title := "我的待办"
	var items []any
	if len(rows) == 0 {
		items = append(items, obj{"tag": "div", "text": text("目前没有待办任务。")})
	} else if more {
		title += fmt.Sprintf(" · 前 %d 条", len(rows))
	} else {
		title += fmt.Sprintf(" · %d 条", len(rows))
	}
	for _, row := range rows {
		// Keep user titles as wrapping plain text. The button only opens the task.
		items = append(items, obj{"tag": "column_set", "flex_mode": "none", "columns": []obj{
			{"tag": "column", "width": "weighted", "weight": 1, "vertical_align": "center", "elements": []obj{
				{"tag": "div", "text": text(row.Task.Title)},
			}},
			{"tag": "column", "width": "auto", "vertical_align": "center", "elements": []obj{
				pageButton(inboxAction(row), n.link(row.Task.ID)),
			}},
		}})
	}
	items = append(items, obj{"tag": "hr"}, buttonRow(
		pageButton("全部待办", n.c.AppURL+"#/inbox"),
		pageButton("我负责的", n.c.AppURL+"#/tasks?owner=me"),
		pageButton("我处理的", n.c.AppURL+"#/tasks?assignee=me"),
	))
	return card(title, "blue", items)
}

func (n *Notifier) taskForm(ctx context.Context, token, subject string) ([]byte, error) {
	viewer, err := n.d.Viewer.Viewer(ctx, token)
	if err != nil {
		return nil, err
	}
	projects, err := n.d.ProjectList.Projects(ctx, token)
	if err != nil {
		return nil, err
	}
	var opts []obj
	for _, p := range projects {
		if p.Archived || (!viewer.CanAdmin && !p.Includes(subject)) {
			continue
		}
		opts = append(opts, obj{"text": text(p.Name), "value": p.ID})
		if len(opts) == 50 {
			break
		}
	}
	if len(opts) == 0 {
		return card("暂无可用项目", "orange", []any{obj{"tag": "div", "text": text("请先创建或加入一个未归档的项目。")}, pageButton("查看项目", n.c.AppURL+"#/projects")}), nil
	}
	members, err := n.d.Members.ListActiveMembers(ctx, n.c.Tenant, az.MemberQuery{})
	if err != nil {
		return nil, err
	}
	people := []obj{{"text": text("我自己"), "value": subject}}
	var others []obj
	for _, m := range members {
		if m.Subject == subject {
			continue
		}
		label := m.Subject
		if m.Name != "" {
			label = m.Name + " · " + m.Subject
		}
		option := obj{"text": text(label), "value": m.Subject}
		if m.OwnerID == subject {
			people = append(people, option)
		} else if len(others) < 50 {
			others = append(others, option)
		}
	}
	people = append(people, others...)
	people = people[:min(50, len(people))]
	return card("创建任务", "blue", []any{
		obj{"tag": "div", "text": text("你是负责人。项目成员可查看任务，提交后标题、目标和验收标准不可修改。")},
		obj{"tag": "form", "name": "new_task", "elements": []any{
			obj{"tag": "select_static", "name": "project", "placeholder": text("选择项目"), "required": true, "options": opts},
			input("title", "任务标题"),
			taskTextArea("goal", "任务内容和目标", true, 4),
			taskTextArea("criteria", "验收标准（选填，可分行填写）", false, 3),
			obj{"tag": "select_static", "name": "assignee", "placeholder": text("处理人（选填，默认不分配）"), "options": people},
			directButton("确认创建", "dm_submit", subject, true),
		}},
	}), nil
}

func directError(err error) string {
	if refused(err) {
		return "请确认账号已关联，且有权操作所选项目和处理人。"
	}
	var e *fault.Error
	if errors.As(err, &e) {
		switch e.Code {
		case fault.CodeIdempotencyKeyReused:
			return "这张卡片已提交，请用 /create 打开新表单。"
		case "project_archived":
			return "项目已归档，请重新选择项目。"
		case "too_long":
			return "请缩短输入内容，标题最多 200 字节。"
		case fault.CodeRequired, fault.CodeInvalid:
			return "请检查项目、标题、目标和处理人。"
		}
	}
	return "暂时无法确认结果，请稍后重试同一张卡片。"
}

func (n *Notifier) directAction(ctx context.Context, a action) (string, string) {
	subject := n.c.Provider + ":" + a.OperatorID
	if n.chat.Replies == chat.RepliesOff || a.EventID == "" || a.OpenMessageID == "" || a.Value.Menu != nil {
		return chat.ToastError, toastStale
	}
	if a.Value.S != subject {
		return chat.ToastError, chat.ToastForbidden
	}
	switch a.Value.A {
	case "dm_agent", "dm_agent_submit":
		if n.d.AgentProfiles == nil {
			return chat.ToastError, toastStale
		}
	case "dm_create", "dm_submit":
		if n.d.TaskCreator == nil {
			return chat.ToastError, toastStale
		}
	}
	if a.Value.A != "dm_submit" && a.Value.A != "dm_agent_submit" {
		body, err := n.directPage(ctx, subject, a.Value.A)
		if err != nil {
			return chat.ToastError, directError(err)
		}
		if _, err = n.api.send(ctx, a.OperatorID, body); err != nil {
			n.warn("direct page failed", a.OpenMessageID, err)
			return chat.ToastError, chat.ToastFailed
		}
		return chat.ToastSuccess, "已发送到私聊"
	}
	token, release, err := n.d.Vouch.Vouch(ctx, n.c.Tenant, subject, via)
	if err != nil {
		return chat.ToastError, directError(err)
	}
	defer release()
	field := func(name string) string { v, _ := a.FormValue[name].(string); return strings.TrimSpace(v) }
	// Pin to the form, not the click: two clicks have different event IDs.
	key := "lark:" + a.Value.A + ":" + a.OpenMessageID
	var body []byte
	if a.Value.A == "dm_submit" {
		in := taskcommand.Create{ProjectID: field("project"), Title: field("title"), Goal: field("goal"), Criteria: field("criteria"), Assignee: field("assignee")}
		if in.ProjectID == "" || in.Title == "" || in.Goal == "" {
			return chat.ToastError, "请选择项目并填写标题和目标。"
		}
		ref, err := n.d.TaskCreator.Create(ctx, token, key, in)
		if err != nil {
			return chat.ToastError, directError(err)
		}
		body = card("任务已创建", "green", []any{obj{"tag": "div", "text": text(in.Title)}, linkButton(n.link(ref.TaskID))})
	} else {
		profile := security.AgentProfile{Name: field("name"), Description: field("description"), Prompt: field("prompt")}
		if profile.Name == "" || profile.Description == "" {
			return chat.ToastError, "请填写 Agent 名称和描述。"
		}
		id, err := n.d.AgentProfiles.CreateOwnAgentProfile(ctx, token, key, subject, profile)
		if err != nil {
			return chat.ToastError, agentFailure(err)
		}
		body = card("Agent 已创建", "green", []any{obj{"tag": "div", "text": text(profile.Name + " · " + id + "\n尚未签发凭证。")}, pageButton("管理 Agent", n.c.AppURL+"#/agent-setup")})
	}
	if err := n.api.update(ctx, a.OpenMessageID, body); err != nil {
		n.warn("direct receipt failed", a.OpenMessageID, err)
		return chat.ToastWarning, "已创建，卡片刷新失败，请勿重复创建。"
	}
	return chat.ToastSuccess, "创建成功"
}
