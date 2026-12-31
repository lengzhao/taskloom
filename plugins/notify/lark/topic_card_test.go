package lark

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/question"
	"github.com/lengzhao/taskloom/cap/task"
	"github.com/lengzhao/taskloom/cap/taskview"
	"github.com/lengzhao/taskloom/cap/taskwait"
)

func TestTopicStatusPerPosition(t *testing.T) {
	name := func(s string) string { return "N" + s }
	active := flow.Position{Status: flow.PhaseActive}
	cases := []struct {
		label string
		v     taskview.View
		want  string
	}{
		{"completed", taskview.View{Snapshot: taskview.Snapshot{Position: flow.Position{Status: flow.PhaseCompleted}}}, "已完成"},
		{"cancelled", taskview.View{Snapshot: taskview.Snapshot{Position: flow.Position{Status: flow.PhaseCancelled}}}, "已取消"},
		{"addressee", taskview.View{Task: task.Task{Owner: "o"}, Snapshot: taskview.Snapshot{Position: active, NextActor: taskview.ActorAddressee,
			Questions: []taskview.OpenQuestion{{Question: question.Question{Addressee: "q"}}}}}, "等 Nq 回答"},
		{"reviewer", taskview.View{Task: task.Task{Owner: "o"}, Snapshot: taskview.Snapshot{Position: active, NextActor: taskview.ActorReviewer}}, "等 No 验收"},
		{"owner", taskview.View{Task: task.Task{Owner: "o"}, Snapshot: taskview.Snapshot{Position: active, NextActor: taskview.ActorOwner}}, "等 No 安排"},
		{"subtasks", taskview.View{Task: task.Task{Owner: "o"}, Snapshot: taskview.Snapshot{Assignee: "a",
			Position: flow.Position{Status: flow.PhaseActive, WaitingOnSubtasks: true}}}, "等待子任务"},
		{"executing", taskview.View{Task: task.Task{Owner: "o"}, Snapshot: taskview.Snapshot{Position: active, Assignee: "a", NextActor: taskview.ActorAssignee}}, "Na 处理中"},
		{"unassigned", taskview.View{Task: task.Task{Owner: "o"}, Snapshot: taskview.Snapshot{Position: active}}, "等 No 安排"},
	}
	for _, c := range cases {
		if got := topicStatus(c.v, name); got != c.want {
			t.Errorf("%s: got %q want %q", c.label, got, c.want)
		}
	}
}

func rootJSON(t *testing.T, in topicInput) (title, template, body string) {
	t.Helper()
	var m struct {
		Header struct {
			Title    struct{ Content string }
			Template string
		}
	}
	b := renderTopicRoot(in)
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	// json escapes < and >; undo that so assertions read naturally.
	return m.Header.Title.Content, m.Header.Template, strings.NewReplacer(`\u003c`, "<", `\u003e`, ">", `\u0026`, "&").Replace(string(b))
}

func TestTopicRootTitleAndMention(t *testing.T) {
	in := topicInput{TaskID: "t1", Title: "[GCK-3] 性能基线", Status: "bot 处理中", Link: "http://x/t1", Owner: "我", OwnerAt: "ou_1"}
	title, tpl, body := rootJSON(t, in)
	if title != "[bot 处理中] [GCK-3] 性能基线" {
		t.Fatalf("title %q", title)
	}
	if tpl != "blue" {
		t.Fatalf("template %q", tpl)
	}
	if !strings.Contains(body, "负责人：<at id=ou_1></at>") || strings.Contains(body, "负责人：我") {
		t.Fatalf("owner not @: %s", body)
	}
	in.OwnerAt = ""
	if _, _, body = rootJSON(t, in); strings.Contains(body, "<at") || !strings.Contains(body, `{"content":"负责人：我","tag":"plain_text"}`) {
		t.Fatalf("unexpected mention: %s", body)
	}
	for status, want := range map[string]string{"等 x 回答": "orange", "等待子任务": "orange", "已完成": "green", "已取消": "grey"} {
		in.Status = status
		if _, tpl, _ = rootJSON(t, in); tpl != want {
			t.Errorf("%s: template %q want %q", status, tpl, want)
		}
	}
}

func TestTopicRootMetaMentions(t *testing.T) {
	in := topicInput{Title: "x", Status: "s", Link: "http://x", Owner: "[a](http://e)", Assignee: "Rock", AssigneeAt: "ou_2", Parent: "*p*"}
	_, _, body := rootJSON(t, in)
	want := "负责人：&#91;a&#93;&#40;http&#58;//e&#41;　处理人：<at id=ou_2></at>　父任务：&#42;p&#42;"
	if !strings.Contains(body, `{"content":"`+want+`","tag":"markdown"}`) {
		t.Fatalf("meta: %s", body)
	}
	if strings.Count(body, "<at") != 1 {
		t.Fatalf("extra mention: %s", body)
	}
}

func replyParas(t *testing.T, c commit.Commit, link string) (string, []map[string]any) {
	t.Helper()
	mt, b := replyText(c, "bot", link, nil)
	var m struct {
		ZhCN struct{ Content [][]map[string]any } `json:"zh_cn"`
	}
	if err := json.Unmarshal(b, &m); err != nil || len(m.ZhCN.Content) != 1 {
		t.Fatalf("bad content %s: %v", b, err)
	}
	return mt, m.ZhCN.Content[0]
}

func TestReplyTextKinds(t *testing.T) {
	cases := map[string]string{
		"comment": "bot（留言）：hi", "question": "bot（提问）：hi", "answer": "bot（回答）：hi",
		"result": "bot（提交结果）：hi", "review.approved": "bot（验收通过）：hi",
		"review.rejected": "bot（验收退回）：hi", "question.closed": "bot（关闭问题）：hi",
		"task.owner": "bot：更换负责人", "plan.changed": "bot：新增了子任务", "task.created": "bot：创建了任务",
		"task.project": "bot：归入项目", "weird.kind": "bot：weird.kind",
	}
	for kind, want := range cases {
		mt, p := replyParas(t, commit.Commit{Kind: kind, Body: "hi"}, "http://l")
		if mt != "post" || len(p) != 1 || p[0]["tag"] != "text" || p[0]["text"] != want {
			t.Errorf("%s: %s %v", kind, mt, p)
		}
	}
}

func TestReplyTruncatedWithLink(t *testing.T) {
	_, p := replyParas(t, commit.Commit{Kind: "comment", Body: strings.Repeat("字", maxReplyRunes+1)}, "http://l")
	if len(p) != 2 || p[1]["tag"] != "a" || p[1]["text"] != "查看全文" || p[1]["href"] != "http://l" {
		t.Fatalf("%v", p)
	}
	if n := len([]rune(p[0]["text"].(string))); n != len([]rune("bot（留言）："))+maxReplyRunes {
		t.Fatalf("len %d", n)
	}
	_, p = replyParas(t, commit.Commit{Kind: "comment", Body: strings.Repeat("字", maxReplyRunes)}, "http://l")
	if len(p) != 1 {
		t.Fatalf("exact fit must not truncate: %v", p)
	}
}

func TestReplyMarkdown(t *testing.T) {
	_, p := replyParas(t, commit.Commit{Kind: "result", Body: "## 章节\n- [文档](https://example.com/a(b)) <at id=all></at>"}, "")
	if len(p) != 5 || p[1]["text"] != "章节" || p[1]["style"].([]any)[0] != "bold" || p[2]["text"] != "\n• " || p[3]["tag"] != "a" || p[3]["href"] != "https://example.com/a(b)" || p[4]["tag"] != "text" {
		t.Fatal(p)
	}
	for _, body := range []string{"[x](javascript:bad)", "`[x](https://example.org)`", "[x](https://user@evil.example)", "[x](https://example.org"} {
		_, p = replyParas(t, commit.Commit{Kind: "comment", Body: body}, "")
		if len(p) != 1 || p[0]["tag"] != "text" {
			t.Fatal(p)
		}
	}
}

// Attachments follow the line: file names as text, each link as a link
// (titled when the author gave a title); the body is still cut at
// maxReplyRunes.
func TestReplyListsFilesAndLinks(t *testing.T) {
	c := commit.Commit{Kind: "result", Body: strings.Repeat("字", maxReplyRunes+1), Files: []string{"f1", "f2"},
		Links: []commit.Link{{URL: "https://a.example/x", Title: "设计稿"}, {URL: "https://b.example/y"}}}
	_, b := replyText(c, "bot", "http://l", []string{"a.pdf", "b.png"})
	var m struct {
		ZhCN struct{ Content [][]map[string]any } `json:"zh_cn"`
	}
	if err := json.Unmarshal(b, &m); err != nil || len(m.ZhCN.Content) != 1 {
		t.Fatalf("bad content %s: %v", b, err)
	}
	p := m.ZhCN.Content[0]
	if len(p) != 7 || p[1]["text"] != "查看全文" ||
		p[2]["tag"] != "text" || p[2]["text"] != "\n附件：a.pdf、b.png" ||
		p[3]["tag"] != "text" || p[3]["text"] != "\n链接：" ||
		p[4]["tag"] != "a" || p[4]["text"] != "设计稿" || p[4]["href"] != "https://a.example/x" ||
		p[5]["text"] != "、" ||
		p[6]["tag"] != "a" || p[6]["text"] != "https://b.example/y" || p[6]["href"] != "https://b.example/y" {
		t.Fatalf("%v", p)
	}
	if n := len([]rune(p[0]["text"].(string))); n != len([]rune("bot（提交结果）："))+maxReplyRunes {
		t.Fatalf("len %d", n)
	}
}

func TestWaitControlPinsRevision(t *testing.T) {
	_, _, body := rootJSON(t, topicInput{TaskID: "a", WaitRevision: "17"})
	for _, part := range []string{"clear_wait", "解除等待", `"c":"17"`} {
		if !strings.Contains(body, part) {
			t.Fatal(part, body)
		}
	}
	_, _, body = rootJSON(t, topicInput{TaskID: "a"})
	if strings.Contains(body, "clear_wait") {
		t.Fatal("unexpected clear control")
	}
}

func TestSubtaskReplyDetails(t *testing.T) {
	w := &world{tasks: map[string]task.Task{
		"child": {ProjectID: "p"}, "other": {ProjectID: "q"}, "hidden": {ProjectID: "p"},
	}}
	n := Notifier{d: Deps{Queries: worldQueries{w: w}}, names: map[string]string{"lark:u1": "小林"}}
	v := taskview.View{Snapshot: taskview.Snapshot{Children: []taskview.PlanTask{
		{TaskID: "other", Title: "跨项目"}, {TaskID: "child", Title: "独立复评"}, {TaskID: "missing", Title: "不可读"},
	}, HiddenChildren: true}}
	for _, tc := range []struct{ body, want string }{
		{"新增子任务 child", "「独立复评」 → 小林"},
		{"新增子任务 other", ""},
		{"新增子任务 hidden", ""},
		{"新增子任务 missing", ""},
		{"child", ""},
	} {
		details := n.replyDetails(context.Background(), "p", v, commit.Commit{Kind: "plan.changed", Body: tc.body})
		if tc.want == "" {
			if len(details) != 0 {
				t.Errorf("%q leaked details: %v", tc.body, details)
			}
		} else if len(details) != 1 || details[0]["tag"] != "text" || details[0]["text"] != tc.want {
			t.Errorf("%q: %v, want %q", tc.body, details, tc.want)
		}
	}
}

func TestWaitTopicReply(t *testing.T) {
	n := Notifier{d: Deps{Tasks: worldTasks{&world{tasks: map[string]task.Task{
		"1": {ProjectID: "p", Title: "接口设计"}, "2": {ProjectID: "other", Title: "机密"},
	}}}}}
	v := taskview.View{Task: task.Task{ID: "source"}}
	v.Wait = &taskwait.Wait{CommitID: "current", Tasks: []string{"1", "2"}, Hidden: 1, Reason: "等评审", CreatedBy: "agent", CreatedAt: time.Now()}
	c := commit.Commit{ID: "current", Kind: "wait.set", Body: v.Wait.Reason, Author: "agent", CreatedAt: v.Wait.CreatedAt}
	render := func() string {
		_, b := replyText(c, "Probe", "", nil, n.replyDetails(context.Background(), "p", v, c)...)
		return string(b)
	}
	got := render()
	for _, want := range []string{"Probe设置了等待", "等评审", "#1 接口设计", "#/task/1", "另有 2 个", "自动解除等待"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %s: %s", want, got)
		}
	}
	if strings.Contains(got, "机密") || strings.Contains(got, "#/task/2") || strings.Contains(got, "wait.set") {
		t.Fatal(got)
	}
	// Same author, reason and timestamp must not match a previous wait.
	c.ID = "previous"
	if got = render(); strings.Contains(got, "接口设计") {
		t.Fatal(got)
	}
	v.Wait.CommitID = ""
	if got = render(); strings.Contains(got, "接口设计") || !strings.Contains(got, "#/task/source") {
		t.Fatal(got)
	}
	if line, _ := replyLine(commit.Commit{Kind: "wait.cleared"}, "Probe"); line != "Probe：已解除等待" {
		t.Fatal(line)
	}
}
