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
// of a timeline line ("留言", "提问", ...); a system line is "系统".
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
	close := strings.Index(line, "）：")
	if close < 0 {
		return "系统"
	}
	open := strings.LastIndex(line[:close], "（")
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
	if len(chats) != 1 || chats[0].Name != "[TL] GoChainKit" || chats[0].Type != "thread" || strings.Join(chats[0].Users, ",") != "owner" {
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
		kind := replyKind(t, r)
		if kind == "留言" && !strings.Contains(r.Content, "bot（lark:owner）") {
			t.Fatal("missing agent owner", r.Content)
		}
		got = append(got, kind)
	}
	// Both progress comments are mirrored. The question has its own action card.
	if want := "留言,留言,处理卡片,回答,提交结果"; strings.Join(got, ",") != want {
		t.Fatal("A's topic", got, "want", want)
	}
	var parentLines []string
	for _, r := range f.lark.threadReplies(roots["P"]) {
		parentLines = append(parentLines, r.Content)
	}
	// P was created after topics started: its topic carries its timeline
	// from the first commit on (the two subtasks added), but not the
	// task.created line the root card already stands for.
	if len(parentLines) != 3 || !strings.Contains(parentLines[0], "调整了子任务") ||
		!strings.Contains(parentLines[1], "调整了子任务") || !strings.Contains(parentLines[2], "子任务 [A] 已完成") {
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

// The migration runbook enables topics before handing projects and tasks to
// the Feishu identity: the handover events then arrive after the baseline,
// open the topics and push the new owner's waits into them. A question
// addressed to the old password account cannot move and gets no card.
func TestTopicsMigrationHandover(t *testing.T) {
	f := setupNotifyWith(t, map[string]any{"topics": true})
	project, e := f.catalog(t).SaveProject(f.ctx, f.owner, "project", catalog.ProjectEdit{Name: "gochainkit", Owner: "owner", Members: []string{"agent"}})
	if e != nil {
		t.Fatal(e)
	}
	inProject := func(key string) string {
		v, e := f.tasks.Create(f.ctx, f.owner, key, taskcommand.Create{Title: key, Goal: "goal", Criteria: "criteria", ProjectID: project})
		if e != nil {
			t.Fatal(e)
		}
		f.assign(t, f.owner, key+"-agent", v.Task.ID, "agent")
		return v.Task.ID
	}
	reviewed := inProject("reviewed")
	s, e := f.ex.Open(f.ctx, f.agent, "reviewed-open", execution.Open{TaskID: reviewed, BasisVersion: f.basis(t, reviewed)})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.results.Submit(f.ctx, f.agent, "reviewed-submit", delivery.Submit{TaskID: reviewed, ExecutionID: s.Execution.ID, Body: "结果"}); e != nil {
		t.Fatal(e)
	}
	asked := inProject("asked")
	if s, e = f.ex.Open(f.ctx, f.agent, "asked-open", execution.Open{TaskID: asked, BasisVersion: f.basis(t, asked)}); e != nil {
		t.Fatal(e)
	}
	if _, e = f.questions().Ask(f.ctx, f.agent, "asked-ask", question.Ask{TaskID: asked, RoundID: s.Position.RoundID, Body: "问 admin", Addressee: "owner"}); e != nil {
		t.Fatal(e)
	}
	f.larkUser(t, "lark:owner") // steps 2–4: the Feishu identity signs in
	f.sync(t)                   // step 5 enables topics first: baseline
	if len(f.lark.sends()) != 0 {
		t.Fatal("baseline pushed", f.lark.sends())
	}

	// Steps 5–6: hand the project and the open tasks to the Feishu identity.
	if _, e = f.catalog(t).SaveProject(f.ctx, f.owner, "project-handover", catalog.ProjectEdit{ID: project, Name: "gochainkit", Owner: "lark:owner", Members: []string{"agent"}, ExpectedVersion: 1}); e != nil {
		t.Fatal(e)
	}
	for _, id := range []string{reviewed, asked} {
		if _, e = f.ownership(t).Handover(f.ctx, f.owner, "handover-"+id, taskcommand.Handover{TaskID: id, Owner: "lark:owner", SeenOwner: "owner"}); e != nil {
			t.Fatal(e)
		}
	}
	f.sync(t)

	chats := f.lark.createdChats()
	if len(chats) != 1 || strings.Join(chats[0].Users, ",") != "owner" {
		t.Fatal("want one group with the new owner", chats)
	}
	roots := map[string]string{}
	for _, m := range f.lark.sends() {
		title := cardTitle(t, m.Content)
		roots[title[strings.Index(title, "] ")+2:]] = m.ID
	}
	if len(f.lark.sends()) != 2 || roots["reviewed"] == "" || roots["asked"] == "" {
		t.Fatal("want a topic per handed-over task", f.lark.sends())
	}
	cards := func(root string) (out []larkReply) {
		for _, r := range f.lark.threadReplies(root) {
			if r.MsgType == "interactive" {
				out = append(out, r)
			}
		}
		return out
	}
	review := cards(roots["reviewed"])
	if len(review) != 1 || buttons(t, review[0].Content)["approve"] == nil {
		t.Fatal("want the new owner's review card in the topic", review)
	}
	if got := f.click(t, "ev-approve", "owner", review[0].ID, buttons(t, review[0].Content)["approve"], nil); got.Type != "success" {
		t.Fatal("approve from the topic", got)
	}
	if c := cards(roots["asked"]); len(c) != 0 {
		t.Fatal("a question to the password account got a card", c)
	}
}

func TestLarkReplayKeepsAcceptedAnswer(t *testing.T) {
	f := setupNotifyWith(t, map[string]any{"topics": true, "replies": "mention"})
	lead := f.larkUser(t, "lark:owner")
	f.sync(t)
	project, e := f.catalog(t).SaveProject(f.ctx, f.owner, "project", catalog.ProjectEdit{Name: "project", Owner: "lark:owner"})
	if e != nil {
		t.Fatal(e)
	}
	v, e := f.tasks.Create(f.ctx, lead, "task", taskcommand.Create{Title: "Task", Goal: "goal", ProjectID: project})
	if e != nil {
		t.Fatal(e)
	}
	a := v.Task.ID
	f.assign(t, lead, "assign", a, "agent")
	ex, e := f.ex.Open(f.ctx, f.agent, "open", execution.Open{TaskID: a, BasisVersion: f.basis(t, a)})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.questions().Ask(f.ctx, f.agent, "ask", question.Ask{TaskID: a, RoundID: ex.Position.RoundID, Body: "用哪个共识？", Addressee: "lark:owner"}); e != nil {
		t.Fatal(e)
	}
	f.sync(t)
	topic, e := f.store.TaskTopic(f.ctx, "t", a)
	if e != nil {
		t.Fatal(e)
	}
	card, err := f.store.Delivery(f.ctx, "t", "lark:owner", a)
	if err != nil || card.Role != "addressee" || card.MessageID == "" {
		t.Fatal("missing question card", card, err)
	}
	const messageID = "om_answer"
	ev := map[string]any{
		"schema": "2.0",
		"header": map[string]any{"event_id": "ev_answer", "event_type": "im.message.receive_v1", "app_id": "cli_xxxxxxxxxxxxxxxx"},
		"event": map[string]any{
			"sender": map[string]any{"sender_type": "user", "sender_id": map[string]any{"user_id": "owner"}},
			"message": map[string]any{"message_id": messageID, "root_id": topic.RootMessageID, "parent_id": card.MessageID, "chat_id": topic.ChatID,
				"chat_type": "group", "message_type": "text", "content": `{"text":"@_user_1 PoA"}`,
				"mentions": []map[string]any{{"key": "@_user_1", "name": "Taskloom", "mentioned_type": "bot", "id": map[string]any{"open_id": "ou_bot"}}}},
		},
	}
	if got := len(f.read(t, a).Questions); got != 1 {
		t.Fatal("expected one open question before reply", got)
	}
	before := f.commitCount(t, a)
	deliver := func() {
		t.Helper()
		if w := f.larkPost(t, ev, nil); w.Code != 200 {
			t.Fatalf("callback status %d: %s", w.Code, w.Body)
		}
	}
	deliver()
	if got := len(f.read(t, a).Questions); got != 0 {
		t.Fatal("first reply did not close the question", got)
	}
	if got := f.commitCount(t, a); got != before+1 {
		t.Fatal("first reply should add exactly one answer", got, before)
	}
	answer := f.lastCommit(t, a)
	if answer.Author != "lark:owner" || answer.Body != "PoA" || answer.Kind != "answer" {
		t.Fatal("unexpected first commit", answer)
	}
	first := f.lark.threadReplies(messageID)
	if len(first) != 1 || !strings.Contains(first[0].Content, "已作为对问题的回答记录") {
		t.Fatal("first reply lacked confirmation", first)
	}
	deliver()
	if got := f.commitCount(t, a); got != before+1 {
		t.Fatal("redelivery should not write again", got, before)
	}
	for _, notice := range f.lark.threadReplies(messageID) {
		if strings.Contains(notice.Content, "回复没有记录") {
			t.Fatalf("redelivery contradicted the saved answer: %+v", notice)
		}
	}
}
