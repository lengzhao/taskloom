package lark

import (
	"encoding/json"
	"strings"
	"testing"
)

type node = map[string]any

func parse(t *testing.T, b []byte) node {
	t.Helper()
	var n node
	if err := json.Unmarshal(b, &n); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, b)
	}
	return n
}

// walk visits every object in the tree.
func walk(v any, f func(node)) {
	switch x := v.(type) {
	case node:
		f(x)
		for _, c := range x {
			walk(c, f)
		}
	case []any:
		for _, c := range x {
			walk(c, f)
		}
	}
}

func callbacks(c node) []node {
	var out []node
	walk(c, func(n node) {
		if bs, ok := n["behaviors"].([]any); ok {
			for _, b := range bs {
				bm := b.(node)
				if bm["type"] == "callback" {
					out = append(out, bm["value"].(node))
				}
			}
		}
	})
	return out
}

func hasInput(c node, name string) bool {
	found := false
	walk(c, func(n node) {
		if n["tag"] == "input" && n["name"] == name {
			found = true
		}
	})
	return found
}

func hasOpenURL(c node, link string) bool {
	found := false
	walk(c, func(n node) {
		if bs, ok := n["behaviors"].([]any); ok {
			for _, b := range bs {
				if bm := b.(node); bm["type"] == "open_url" && bm["default_url"] == link {
					found = true
				}
			}
		}
	})
	return found
}

func find(cbs []node, pred func(node) bool) []node {
	var out []node
	for _, c := range cbs {
		if pred(c) {
			out = append(out, c)
		}
	}
	return out
}

func TestCardsPerRole(t *testing.T) {
	base := cardInput{
		TaskID: "task-1", Title: `带"引号"
和换行`, Link: "https://x/v1/app#/task/task-1", Summary: "summary",
		QuestionID: "q-1", ResultID: "c-9", Self: "user:me",
		Agents: []agentOption{{"agent:a", "A"}, {"agent:b", "B"}, {"agent:c", "C"}, {"agent:d", "D"}},
	}
	for _, role := range []string{"addressee", "reviewer", "assignee", "owner"} {
		in := base
		in.Role = role
		c := parse(t, renderCard(in))
		if c["schema"] != "2.0" || c["config"].(node)["update_multi"] != true {
			t.Errorf("%s: schema/config wrong", role)
		}
		if !hasOpenURL(c, in.Link) {
			t.Errorf("%s: missing open-task link", role)
		}
		if !strings.Contains(string(renderCard(in)), "和换行") && !strings.Contains(string(renderCard(in)), `\n`) {
			t.Errorf("%s: title lost", role)
		}
		cbs := callbacks(c)
		assigns := find(cbs, func(v node) bool { return v["a"] == "assign" || v["a"] == "assign_pick" })
		selfs := find(assigns, func(v node) bool { return v["s"] == in.Self })
		switch role {
		case "addressee":
			if !hasInput(c, "answer") || len(find(cbs, func(v node) bool { return v["a"] == "answer" && v["q"] == "q-1" && v["t"] == "task-1" })) != 1 {
				t.Errorf("addressee card wrong: %v", cbs)
			}
		case "reviewer":
			if len(find(cbs, func(v node) bool { return v["a"] == "approve" && v["c"] == "c-9" && v["t"] == "task-1" })) != 1 ||
				len(find(cbs, func(v node) bool { return v["a"] == "reject" && v["c"] == "c-9" })) != 1 || !hasInput(c, "reason") {
				t.Errorf("reviewer card wrong: %v", cbs)
			}
		case "assignee":
			if len(selfs) != 0 || len(assigns) != 1 {
				t.Errorf("assignee: self=%d assigns=%d", len(selfs), len(assigns))
			}
		case "owner":
			if len(selfs) != 1 || len(assigns) != 2 {
				t.Errorf("owner: self=%d assigns=%d", len(selfs), len(assigns))
			}
		}
	}
}

func TestSummaryTruncatedAndDoneStatic(t *testing.T) {
	in := cardInput{TaskID: "t", Title: "T", Role: "owner", Link: "https://x", Summary: strings.Repeat("字", 500)}
	b := renderCard(in)
	if strings.Contains(string(b), strings.Repeat("字", 301)) || !strings.Contains(string(b), strings.Repeat("字", 300)) {
		t.Fatal("summary not truncated to 300 runes")
	}
	d := parse(t, renderDone("标题", "https://x/t", "已处理", doneInput{}))
	if d["schema"] != "2.0" || d["config"].(node)["update_multi"] != true {
		t.Fatal("done card needs schema 2.0 and update_multi")
	}
	walk(d, func(n node) {
		if _, ok := n["behaviors"]; ok {
			t.Error("done card has behaviors")
		}
	})
	if !strings.Contains(string(renderDone("标题", "https://x/t", "已处理", doneInput{})), "已处理") {
		t.Fatal("note missing")
	}
}

func TestUnknownRoleRendersNothing(t *testing.T) {
	for _, role := range []string{"", "bogus", "Owner"} {
		in := cardInput{TaskID: "t", Title: "T", Role: role, Link: "https://x", Self: "user:me",
			Agents: []agentOption{{"agent:a", "A"}}}
		if b := renderCard(in); b != nil {
			t.Errorf("role %q rendered %s", role, b)
		}
	}
}

// Goal, question and result text come from other people or Agents: they are
// shown as plain text, never parsed as markdown (no links in a bot's card).
func TestSummaryIsPlainText(t *testing.T) {
	evil := "看这里 [x](https://evil.example) **粗**"
	for _, role := range []string{"addressee", "reviewer", "assignee", "owner"} {
		c := parse(t, renderCard(cardInput{TaskID: "t", Title: "T", Role: role, Link: "https://x", Summary: evil}))
		plain := 0
		walk(c, func(n node) {
			content, _ := n["content"].(string)
			if !strings.Contains(content, "evil.example") {
				return
			}
			if n["tag"] != "plain_text" {
				t.Errorf("%s: summary in %v", role, n["tag"])
			}
			plain++
		})
		if plain != 1 {
			t.Errorf("%s: summary shown %d times as plain text", role, plain)
		}
	}
}

// A head given in the input replaces the role's own head.
func TestCardHeadOverride(t *testing.T) {
	b := string(renderCard(cardInput{TaskID: "t", Title: "T", Role: "assignee", Link: "https://x", Head: "被退回", Summary: "缺少截图"}))
	if !strings.Contains(b, "被退回") || strings.Contains(b, "分给你处理") || !strings.Contains(b, "缺少截图") {
		t.Fatal(b)
	}
}

// A question with ready answers gets one answer button each, the recommended
// one first as primary, and keeps the free-text form.
func TestQuestionCardOptions(t *testing.T) {
	c := parse(t, renderCard(cardInput{TaskID: "task-1", Title: "T", Role: "addressee", Link: "https://x", Summary: "CSV 还是 Excel？",
		QuestionID: "q-1", Options: []string{"Excel", "CSV"}, Recommended: "CSV"}))
	picks := find(callbacks(c), func(v node) bool { return v["a"] == "answer" && v["q"] == "q-1" && v["o"] != nil })
	if len(picks) != 2 || picks[0]["o"] != "CSV" || picks[1]["o"] != "Excel" || !hasInput(c, "answer") {
		t.Fatalf("option buttons %v", picks)
	}
	raw := string(renderCard(cardInput{TaskID: "task-1", Role: "addressee", QuestionID: "q-1", Options: []string{"Excel", "CSV"}, Recommended: "CSV"}))
	if !strings.Contains(raw, "CSV（推荐）") || strings.Index(raw, "CSV（推荐）") > strings.Index(raw, `"Excel"`) {
		t.Fatalf("recommended option not first: %s", raw)
	}
}

func TestAgentControl(t *testing.T) {
	agents := []agentOption{{"a", "A"}, {"b", "B"}, {"c", "C"}, {"d", "D"}}
	for _, n := range []int{0, 1, 2, 4} {
		for _, body := range [][]byte{
			renderTopicRoot(topicInput{TaskID: "task", Agents: agents[:n]}),
			renderCard(cardInput{TaskID: "task", Role: "assignee", Agents: agents[:n]}),
		} {
			c := parse(t, body)
			if strings.Contains(string(body), `"name":"message"`) != (n > 0) {
				t.Fatal("missing or unexpected message field", string(body))
			}
			picks := 0
			walk(c, func(x node) {
				if x["tag"] != "select_static" {
					return
				}
				picks++
				options := x["options"].([]any)
				if len(options) != n || options[n-1].(node)["value"] != agents[n-1].Subject {
					t.Fatal(options)
				}
			})
			if (picks == 1) != (n > 1) || (len(callbacks(c)) == 0) != (n == 0) || strings.Contains(string(body), "交给 A\"") != (n == 1) {
				t.Fatal(n, string(body))
			}
		}
	}
}

func TestDecisionBody(t *testing.T) {
	body := strings.Repeat("字", 6600) + "末尾"
	for _, role := range []string{"reviewer", "addressee", "assignee"} {
		in := cardInput{Role: role, Summary: body, Link: "https://x"}
		if role == "assignee" {
			in.Head = headReturned
		}
		if !strings.Contains(string(renderCard(in)), body) {
			t.Errorf("%s lost body", role)
		}
	}
	done := renderDone("T", "https://x", "已处理", doneInput{Head: "提交的结果", Summary: body, Outcome: "已退回"})
	if !strings.Contains(string(done), body) {
		t.Error("done lost body")
	}
	large := renderCard(cardInput{Role: "reviewer", Summary: strings.Repeat("<", 19000), Link: "https://x"})
	if len(large) > decisionCardBudget || !strings.Contains(string(large), "打开任务查看全文") || !strings.Contains(string(large), "https://x") {
		t.Error("missing overflow fallback")
	}
}
