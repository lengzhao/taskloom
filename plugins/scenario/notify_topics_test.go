package scenario_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/lengzhao/taskloom/cap/catalog"
	"github.com/lengzhao/taskloom/cap/delivery"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/question"
	"github.com/lengzhao/taskloom/cap/taskcommand"
)

// replyKind names a topic reply by what it is: an action card, or the label
// of a timeline line ("进度", "提问", ...); a system line is "系统".
func replyKind(t *testing.T, r larkReply) string {
	t.Helper()
	if r.MsgType == "interactive" {
		return "处理卡片"
	}
	if r.MsgType == "text" {
		return "文本"
	}
	var post struct {
		ZhCN struct {
			Content [][]struct{ Text string }
		} `json:"zh_cn"`
	}
	if e := json.Unmarshal([]byte(r.Content), &post); e != nil || len(post.ZhCN.Content) == 0 {
		t.Fatal("reply content", r.Content, e)
	}
	line := post.ZhCN.Content[0][0].Text
	open, close := strings.Index(line, "（"), strings.Index(line, "）：")
	if open < 0 || close < open {
		return "系统"
	}
	return line[open+len("（") : close]
}

// cardTitle is the header title of a rendered card.
func cardTitle(t *testing.T, content string) string {
	t.Helper()
	var c struct {
		Header struct {
			Title struct{ Content string }
		}
	}
	if e := json.Unmarshal([]byte(content), &c); e != nil {
		t.Fatal(e)
	}
	return c.Header.Title.Content
}

// A project with a parent and two required subtasks, run end to end through
// the real graph: one group, one topic per task, the subtask's timeline
// replied into its topic in order, the owner's question card answered through
// the card callback, and the parent told when the subtask completes.
func TestTopicsEndToEnd(t *testing.T) {
	f := setupNotifyWith(t, map[string]any{"topics": true})
	lead := f.larkUser(t, "lark:owner")
	if e := f.security.Create(f.ctx, f.owner, "create-bot", identity.Principal{Tenant: "t", ID: "bot", Kind: "agent", OwnerID: "lark:owner"}); e != nil {
		t.Fatal(e)
	}
	bot := f.credential(t, "bot", "issue-bot")
	f.sync(t) // baseline

	project, e := f.catalog(t).SaveProject(f.ctx, f.owner, "project", catalog.ProjectEdit{Name: "GoChainKit", Description: "链", Owner: "lark:owner", Members: []string{"bot"}})
	if e != nil {
		t.Fatal(e)
	}
	parent, e := f.tasks.Create(f.ctx, lead, "parent", taskcommand.Create{Title: "P", Goal: "goal", Criteria: "criteria", ProjectID: project})
	if e != nil {
		t.Fatal(e)
	}
	sub := func(title string) string {
		v, e := f.tasks.Create(f.ctx, lead, "sub-"+title, taskcommand.Create{Title: title, Goal: "goal", Criteria: "criteria",
			ProjectID: project, ParentID: parent.Task.ID, Required: true, Acceptance: flow.AcceptanceNone})
		if e != nil {
			t.Fatal(e)
		}
		return v.Task.ID
	}
	a := sub("A")
	sub("B")
	f.sync(t)

	chats := f.lark.createdChats()
	if len(chats) != 1 || chats[0].Name != "GoChainKit" || chats[0].Type != "thread" || strings.Join(chats[0].Users, ",") != "owner" {
		t.Fatal("want one topic group with the owner only", chats)
	}
	roots := map[string]string{} // task title -> root message ID
	for _, s := range f.lark.sends() {
		if s.Chat != chats[0].ID {
			t.Fatal("card sent outside the group", s)
		}
		title := cardTitle(t, s.Content)
		roots[title[strings.Index(title, "] ")+2:]] = s.ID
	}
	if len(roots) != 3 || roots["P"] == "" || roots["A"] == "" || roots["B"] == "" {
		t.Fatal("want three topics", f.lark.sends())
	}

	// bot takes A, reports twice and asks the owner.
	f.assign(t, lead, "a-bot", a, "bot")
	s, e := f.ex.Open(f.ctx, bot, "a-open", execution.Open{TaskID: a, BasisVersion: f.basis(t, a)})
	if e != nil {
		t.Fatal(e)
	}
	f.sync(t)
	for _, key := range []string{"进度一", "进度二"} {
		if e = f.comment(bot, key, a); e != nil {
			t.Fatal(e)
		}
	}
	f.sync(t)
	if _, e = f.questions().Ask(f.ctx, bot, "a-ask", question.Ask{TaskID: a, RoundID: s.Position.RoundID, Body: "用哪个共识？", Addressee: "lark:owner"}); e != nil {
		t.Fatal(e)
	}
	f.sync(t)

	// The owner answers in the card inside A's topic.
	var card larkReply
	for _, r := range f.lark.threadReplies(roots["A"]) {
		if r.MsgType == "interactive" {
			card = r
		}
	}
	if card.ID == "" || !strings.Contains(card.Content, `\u003cat id=owner\u003e`) {
		t.Fatal("no action card @-ing the owner in A's topic", f.lark.threadReplies(roots["A"]))
	}
	if got := f.click(t, "ev-answer", "owner", card.ID, buttons(t, card.Content)["answer_submit"], map[string]any{"answer": "PoA"}); got.Type != "success" {
		t.Fatal("answer", got)
	}
	f.sync(t)

	// bot submits A, which needs no acceptance and completes.
	if _, e = f.results.Submit(f.ctx, bot, "a-submit", delivery.Submit{TaskID: a, ExecutionID: s.Execution.ID, Body: "完成"}); e != nil {
		t.Fatal(e)
	}
	if v := f.read(t, a); v.Position.Status != flow.PhaseCompleted {
		t.Fatal("A not completed", v.Position)
	}
	f.sync(t)

	var got []string
	for _, r := range f.lark.threadReplies(roots["A"]) {
		got = append(got, replyKind(t, r))
	}
	if want := "进度,进度,提问,处理卡片,回答,提交结果"; strings.Join(got, ",") != want {
		t.Fatal("A's topic", got, "want", want)
	}
	var parentLines []string
	for _, r := range f.lark.threadReplies(roots["P"]) {
		parentLines = append(parentLines, r.Content)
	}
	if len(parentLines) != 1 || !strings.Contains(parentLines[0], "子任务 [A] 已完成") {
		t.Fatal("parent topic", parentLines)
	}

	// The root card refresh held back by the 10s interval is flushed once
	// it has passed.
	tp, e := f.store.TaskTopic(f.ctx, "t", a)
	if e != nil {
		t.Fatal(e)
	}
	tp.RefreshedAt = tp.RefreshedAt.Add(-time.Minute)
	if e = f.store.SaveTaskTopic(f.ctx, tp); e != nil {
		t.Fatal(e)
	}
	f.sync(t)
	up := f.lark.updates(roots["A"])
	if len(up) == 0 || !strings.HasPrefix(cardTitle(t, up[len(up)-1]), "[已完成] ") {
		t.Fatal("A's root card not shown as done", up)
	}
	if len(f.lark.createdChats()) != 1 {
		t.Fatal("group created again", f.lark.createdChats())
	}
}
