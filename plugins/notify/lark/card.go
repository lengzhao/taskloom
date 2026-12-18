package lark

import (
	"cmp"
	"encoding/json"
	"strings"

	"github.com/lengzhao/taskloom/runtime/chat"
)

// cardInput is everything one card shows; built by the worker from the
// person's own view of the task.
type cardInput struct {
	Menu                      *chat.MenuRef
	Private                   bool // contains facts visible only to the recipient
	TaskID, Title, Role, Link string
	Head                      string        // replaces the role's own head when set (被退回)
	Summary                   string        // goal / question body / result or return reason
	QuestionID                string        // addressee
	Options                   []string      // addressee: the question's ready answers, one button each
	Recommended               string        // addressee: the option the asker recommends
	ResultID                  string        // reviewer: the result commit ID
	Agents                    []agentOption // the person's own active Agents
	Self                      string        // owner role: "我来处理" assigns to this subject
	Mention                   string        // Feishu ID (idType) @'d at the top; set only for a card in a topic
}

type agentOption struct{ Subject, Name string }

// Heads a handler card shows instead of 分给你处理.
const (
	headReturned = "被退回"
)

const (
	maxSummaryRunes = 300
)

type obj = map[string]any

// cbValue is the button payload (see chat.Value).
type cbValue = chat.Value

func text(s string) obj { return obj{"tag": "plain_text", "content": s} }

func markdown(s string) obj { return obj{"tag": "markdown", "content": s} }

// lead is the card's fixed heading in markdown, then the summary, which comes
// from other people or Agents, as plain text: nothing in it becomes a link.
func lead(head, summary string) []any {
	return []any{markdown("**" + head + "**"), obj{"tag": "div", "text": text(summary)}}
}

func callbackButton(label, name, kind string, v cbValue, form bool) obj {
	b := obj{
		"tag": "button", "text": text(label), "type": kind,
		"behaviors": []any{obj{"type": "callback", "value": v}},
	}
	if name != "" {
		b["name"] = name
	}
	if form {
		b["form_action_type"] = "submit"
	}
	return b
}

func linkButton(link string) obj {
	return obj{
		"tag": "button", "text": text("打开任务"), "type": "default",
		"behaviors": []any{obj{"type": "open_url", "default_url": link}},
	}
}

func input(name, placeholder string) obj {
	return obj{"tag": "input", "name": name, "placeholder": text(placeholder), "required": true}
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func card(title, template string, elements []any) []byte {
	b, _ := json.Marshal(obj{
		"schema": "2.0",
		"config": obj{"update_multi": true},
		"header": obj{"title": text(title), "template": template},
		"body":   obj{"elements": elements},
	})
	return b
}

// Only a handover by the current handler can carry a message.
// An owner's initial assignment keeps its existing quick controls.
func agentControl(agents []agentOption, v cbValue, kind string, handover bool) []any {
	if len(agents) == 0 {
		return nil
	}
	var elements []any
	label, name := "交给 Agent", v.A+"_0"
	if len(agents) == 1 {
		v.S = agents[0].Subject
		label = "交给 " + agents[0].Name
	} else {
		options := make([]obj, 0, len(agents))
		for _, agent := range agents {
			options = append(options, obj{"text": text(agent.Name), "value": agent.Subject})
		}
		v.A += "_pick"
		pick := obj{"tag": "select_static", "name": v.A, "placeholder": text(label), "options": options}
		if !handover && v.Menu == nil {
			pick["behaviors"] = []any{obj{"type": "callback", "value": v}}
			return []any{pick}
		}
		pick["required"] = true
		elements = append(elements, pick)
		name = v.A + "_submit"
	}
	if !handover && len(elements) > 0 {
		return []any{obj{"tag": "form", "name": "assign_form", "elements": append(elements, callbackButton("确认分配", name, kind, v, true))}}
	}
	submit := callbackButton(label, name, kind, v, handover)
	if !handover {
		return []any{submit}
	}
	note := input("message", "补充要求（可选）")
	note["required"] = false
	return []any{obj{"tag": "form", "name": "handover_form", "elements": append(elements, note, submit)}}
}

// optionButtons answers the question with one click per ready answer; the
// recommended one comes first as the primary button.
func optionButtons(in cardInput) []any {
	var out []any
	for i, o := range in.Options {
		label, kind := o, "default"
		if o == in.Recommended {
			label, kind = o+"（推荐）", "primary"
		}
		b := callbackButton(label, "option_"+itoa(i), kind, cbValue{A: "answer", T: in.TaskID, Menu: in.Menu, Q: in.QuestionID, O: o}, false)
		if o == in.Recommended {
			out = append([]any{b}, out...)
		} else {
			out = append(out, b)
		}
	}
	return out
}

func itoa(i int) string { return string(rune('0' + i)) }

// Budget the serialized card, including controls and JSON escaping.
const decisionCardBudget = 24 * 1024

func decisionCard(body string, build func(string) []byte) []byte {
	b := build(body)
	if len(b) <= decisionCardBudget {
		return b
	}
	return build(preview(body))
}

func preview(body string) string {
	if short := truncate(body, maxSummaryRunes); short != body {
		return short + "…\n（内容较长，请打开任务查看全文）"
	}
	return body
}

// renderCard renders the card for the role the person is waiting in. An
// unknown or empty Role returns nil: the caller treats nil as nothing to push.
func renderCard(in cardInput) []byte {
	head, actions := cardActions(in)
	if head == "" {
		return nil
	}
	summary := in.Summary
	if in.Role == "owner" || (in.Role == "assignee" && in.Head != headReturned) {
		summary = truncate(summary, maxSummaryRunes)
	}
	build := func(body string) []byte {
		els := append(lead(head, body), actions...)
		els = append(els, linkButton(in.Link))
		if in.Mention != "" {
			els = append([]any{markdown("<at id=" + in.Mention + "></at>")}, els...)
		}
		return card(in.Title, "blue", els)
	}
	return decisionCard(summary, build)
}

func rejectForm(in cardInput) obj {
	return obj{"tag": "form", "name": "reject_form", "elements": []any{
		input("reason", "退回原因（必填）"),
		callbackButton("退回", "reject_submit", "danger",
			cbValue{A: "reject", T: in.TaskID, Menu: in.Menu, C: in.ResultID}, true),
	}}
}

// Notifications and the compact menu share controls, but not their summaries.
func cardActions(in cardInput) (string, []any) {
	var actions []any
	var head string

	switch in.Role {
	case "addressee":
		head = cmp.Or(in.Head, "有人向你提问")
		actions = optionButtons(in)
		actions = append(actions, obj{
			"tag": "form", "name": "answer_form", "elements": []any{
				input("answer", "输入你的回答"),
				callbackButton("回答", "answer_submit", "primary",
					cbValue{A: "answer", T: in.TaskID, Menu: in.Menu, Q: in.QuestionID}, true),
			},
		})
	case "reviewer":
		head = cmp.Or(in.Head, "等你验收")
		actions = append(actions,
			callbackButton("通过", "approve", "primary", cbValue{A: "approve", T: in.TaskID, Menu: in.Menu, C: in.ResultID}, false),
			rejectForm(in),
		)
	case "assignee":
		head = cmp.Or(in.Head, "分给你处理")
		actions = append(actions, agentControl(in.Agents, cbValue{A: "assign", T: in.TaskID, Menu: in.Menu}, "default", true)...)
	case "owner":
		head = cmp.Or(in.Head, "等你安排")

		if in.Self != "" {
			actions = append(actions, callbackButton("我来处理", "assign_self", "primary",
				cbValue{A: "assign", T: in.TaskID, Menu: in.Menu, S: in.Self}, false))
		}
		actions = append(actions, agentControl(in.Agents, cbValue{A: "assign", T: in.TaskID, Menu: in.Menu}, "default", false)...)
	default:
		return "", nil
	}
	return head, actions
}

// renderJoined is the one-time note to someone added as a participant: who
// added them and the task's goal, both plain text, and a link. No buttons.
func renderJoined(title, goal, by, link string) []byte {
	els := []any{markdown("**你被加入了任务**"), obj{"tag": "div", "text": text("加入人：" + by)}}
	if goal != "" {
		els = append(els, obj{"tag": "div", "text": text(truncate(goal, maxSummaryRunes))})
	}
	return card(title, "blue", append(els, linkButton(link)))
}

// doneInput is what a static card keeps from the card it replaces (see
// Notifier.doneInput); empty fields are left out.
type doneInput struct {
	Head, Summary string   // e.g. "老板 的提问" and the question's text
	Options       []string // the question's ready answers, listed as text
	Outcome       string   // how it ended, e.g. the answer or the review
	Note          string   // the end note that goes with Outcome
}

// renderDone is the static card that replaces an actionable one once the
// task no longer waits on this person: what it was about, how it ended, and
// the end note; no buttons, no callbacks. Text from people stays plain text.
func renderDone(title, link, note string, in doneInput) []byte {
	build := func(summary, outcome string) []byte {
		var els []any
		if in.Head != "" {
			els = append(els, lead(in.Head, summary)...)
		}
		if len(in.Options) > 0 {
			els = append(els, obj{"tag": "div", "text": text("选项：" + strings.Join(in.Options, " / "))})
		}
		if in.Outcome != "" {
			els = append(els, obj{"tag": "div", "text": text(outcome)})
		}
		return card(title, "grey", append(els, markdown(note+"\n[打开任务]("+link+")")))
	}
	b := build(in.Summary, in.Outcome)
	if len(b) > decisionCardBudget {
		return build(preview(in.Summary), preview(in.Outcome))
	}
	return b
}
