package lark

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/taskview"
)

// topicInput is everything a topic's root card shows.
type topicInput struct {
	WaitRevision string
	Agents       []agentOption

	TaskID, Title, Link     string
	Status                  string // from topicStatus
	Owner, Assignee, Parent string // display names; Parent "" means no parent
	ParentLink              string
	Goal                    string // cut to maxGoalRunes
	Latest                  string // newest activity, the first line of its reply text, cut to maxLatestRunes
	LatestAt                time.Time
	OwnerAt, AssigneeAt     string // Feishu IDs (idType) shown as @ in place of the names; "" shows the name
	Hint                    string // how to reply into the task (replyHint); "" when replies are off
}

// replyHint tells the topic how a reply reaches the task.
func replyHint(replies string) string {
	switch replies {
	case "all":
		return "在话题里直接回复即可记到任务，发送 /menu 查看操作，/help 查看帮助"
	case "mention":
		return "在话题里 @我 回复即可记到任务，@我 发送 /menu 查看操作，@我 发送 /help 查看帮助"
	}
	return ""
}

const (
	maxReplyRunes  = 1500
	maxGoalRunes   = 200
	maxLatestRunes = 100
)

// topicStatus says what the task waits on, from the view's facts. name turns
// a subject into a display name.
func topicStatus(v taskview.View, name func(subject string) string) string {
	switch v.Position.Status {
	case flow.PhaseCompleted:
		return "已完成"
	case flow.PhaseCancelled:
		return "已取消"
	}
	if v.Wait != nil && v.NextActor == "" {
		return "等待依赖任务：" + truncate(v.Wait.Reason, 60)
	}
	owner := name(v.Task.Owner)
	switch v.NextActor {
	case taskview.ActorAddressee:
		if len(v.Questions) > 0 {
			return "等 " + name(v.Questions[0].Addressee) + " 回答"
		}
	case taskview.ActorReviewer:
		if v.Review != nil {
			return "等 " + name(v.Review.Reviewer) + " 验收"
		}
		return "等 " + owner + " 验收"
	case taskview.ActorOwner:
		if v.Position.WaitingOnSubtasks {
			return "等待子任务"
		}
		return "等 " + owner + " 安排"
	}
	if v.Position.WaitingOnSubtasks {
		return "等待子任务"
	}
	if v.Assignee != "" {
		return name(v.Assignee) + " 处理中"
	}
	return "等 " + owner + " 安排"
}

func topicTemplate(status string) string {
	switch {
	case status == "已完成":
		return "green"
	case status == "已取消":
		return "grey"
	case strings.HasPrefix(status, "等"):
		return "orange"
	}
	return "blue"
}

// renderTopicRoot renders the topic's first message. Goal, Latest and names
// come from people or Agents, so they go in plain-text elements; the meta
// line turns markdown only to @ the owner or assignee, with every name in it
// escaped.
func renderTopicRoot(in topicInput) []byte {
	var els []any
	if g := truncate(in.Goal, maxGoalRunes); g != "" {
		els = append(els, obj{"tag": "div", "text": text(g)})
	}
	els = append(els, topicMeta(in))
	if l := truncate(in.Latest, maxLatestRunes); l != "" {
		els = append(els, obj{"tag": "div", "text": text("最新：" + l + "　" + in.LatestAt.Format("01-02 15:04"))})
	}
	els = append(els, agentControl(in.Agents, cbValue{A: "delegate", T: in.TaskID}, "primary", true)...)
	if in.WaitRevision != "" {
		els = append(els, callbackButton("解除等待", "clear_wait", "default", cbValue{A: "clear_wait", T: in.TaskID, C: in.WaitRevision}, false))
	}
	els = append(els, linkButton(in.Link))
	if in.Parent != "" && in.ParentLink != "" {
		b := linkButton(in.ParentLink)
		b["text"] = text("打开父任务")
		els = append(els, b)
	}
	if in.Hint != "" {
		els = append(els, obj{"tag": "div", "text": obj{"tag": "plain_text", "content": in.Hint, "text_size": "notation", "text_color": "grey"}})
	}
	return card("["+in.Status+"] "+in.Title, topicTemplate(in.Status), els)
}

// topicMeta is the line of owner, assignee and parent. A person with a Feishu
// ID is an @ (the root card's @ also subscribes them to the topic); everyone
// else is their name. Without any @ it is a plain-text element.
func topicMeta(in topicInput) obj {
	md := in.OwnerAt != "" || in.AssigneeAt != ""
	who := func(name, id string) string {
		switch {
		case id != "":
			return "<at id=" + id + "></at>"
		case md:
			return escapeMarkdown(name)
		}
		return name
	}
	meta := "负责人：" + who(in.Owner, in.OwnerAt)
	if in.Assignee != "" {
		meta += "　处理人：" + who(in.Assignee, in.AssigneeAt)
	}
	if in.Parent != "" {
		meta += "　父任务：" + who(in.Parent, "")
	}
	if md {
		return markdown(meta)
	}
	return obj{"tag": "div", "text": text(meta)}
}

// escapeMarkdown makes s literal in a card's markdown: every character that
// markdown or its tags read becomes an HTML entity.
func escapeMarkdown(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune("\\`*_~[]()<>&#+-!|{}.:", r) {
			b.WriteString("&#" + strconv.Itoa(int(r)) + ";")
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

var replyLabels = map[string]string{
	"wait.set": "设置了等待", "comment": "留言", "question": "提问", "answer": "回答", "result": "提交结果",
	"review.approved": "验收通过", "review.rejected": "验收退回", "question.closed": "关闭问题",
}

var systemKinds = map[string]string{
	"task.cancelled": "取消了任务",
	"task.created":   "创建了任务", "task.project": "归入项目", "task.owner": "更换负责人",
	"plan.changed": "新增了子任务", "wait.cleared": "已解除等待",
}

// replyLine is the one-line text of a timeline commit, its body cut to
// maxReplyRunes; truncated says it was cut.
func replyLine(c commit.Commit, author string) (line string, truncated bool) {
	if label, ok := replyLabels[c.Kind]; ok {
		body := c.Body
		if c.Kind == "wait.set" {
			body = "\n等待原因：" + body
		}
		if r := []rune(body); len(r) > maxReplyRunes {
			body, truncated = string(r[:maxReplyRunes]), true
		}
		if c.Kind == "wait.set" {
			return author + label + body, truncated
		}
		return author + "（" + label + "）：" + body, truncated
	}
	kind := c.Kind
	if n, ok := systemKinds[kind]; ok {
		kind = n
	}
	return author + "：" + kind, false
}

// replyText renders a timeline commit as a post message. The body is always a
// plain "text" node, so links and <at> in it stay literal. A body over
// maxReplyRunes is cut and followed by a link to the full text. Attachments
// follow on their own lines: the file names (files, in the commit's order) as
// text, each http(s) link as a link titled by its title or URL.
func replyText(c commit.Commit, author, link string, files []string, details ...obj) (msgType string, content []byte) {
	line, truncated := replyLine(c, author)
	para := []obj{{"tag": "text", "text": line}}
	if truncated {
		para = append(para, obj{"tag": "a", "text": "查看全文", "href": link})
	}
	para = append(para, details...)
	if len(files) > 0 {
		para = append(para, obj{"tag": "text", "text": "\n附件：" + strings.Join(files, "、")})
	}
	for i, l := range c.Links {
		if i == 0 {
			para = append(para, obj{"tag": "text", "text": "\n链接："})
		} else {
			para = append(para, obj{"tag": "text", "text": "、"})
		}
		title := l.Title
		if title == "" {
			title = l.URL
		}
		if strings.HasPrefix(l.URL, "https://") || strings.HasPrefix(l.URL, "http://") {
			para = append(para, obj{"tag": "a", "text": title, "href": l.URL})
		} else {
			para = append(para, obj{"tag": "text", "text": title})
		}
	}
	b, _ := json.Marshal(obj{"zh_cn": obj{"content": []any{para}}})
	return "post", b
}
