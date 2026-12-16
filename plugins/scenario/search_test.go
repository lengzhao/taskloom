package scenario_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/cap/taskview"
)

func rowIDs(rows []taskview.Summary) []string {
	ids := []string{}
	for _, r := range rows {
		ids = append(ids, r.Task.ID)
	}
	slices.Sort(ids)
	return ids
}

func sorted(ids ...string) []string {
	slices.Sort(ids)
	return ids
}

// Every word must appear in the title or the goal, ignoring case; tasks the
// caller cannot read never match.
func TestListFindsTasksByTitleAndGoal(t *testing.T) {
	f := setup(t, nil)
	outsider := f.human(t, "outsider")
	create := func(key, title, goal string) string {
		d, e := f.tasks.Create(f.ctx, f.owner, key, taskcommand.Create{ProjectID: "private", Title: title, Goal: goal})
		if e != nil {
			t.Fatal(e)
		}
		return d.Task.ID
	}
	a := create("a", "Weekly 周报", "汇总进展")
	b := create("b", "修复登录", "排查 OAuth 回调")
	c := create("c", "周会", "准备 weekly 材料")
	d := create("d", "周报 草稿", "g")
	find := func(token, q string) []string {
		t.Helper()
		rows, _, e := f.query.List(f.ctx, token, taskview.ListFilter{Query: q})
		if e != nil {
			t.Fatal(q, e)
		}
		return rowIDs(rows)
	}
	cases := []struct {
		token, q string
		want     []string
	}{
		{f.owner, "weekly 周", sorted(a, c)},
		{f.owner, "  oauth   修复 ", sorted(b)},
		{f.owner, "不存在", []string{}},
		{f.owner, "   ", sorted(a, b, c, d)},
		{outsider, "周报", []string{}},
	}
	for _, tc := range cases {
		if got := find(tc.token, tc.q); !slices.Equal(got, tc.want) {
			t.Fatalf("q=%q got %v want %v", tc.q, got, tc.want)
		}
	}
	if _, _, e := f.query.List(f.ctx, f.owner, taskview.ListFilter{Query: "a b c d e f g h i"}); !errors.Is(e, fault.ErrInput) {
		t.Fatal("nine words accepted", e)
	}
}

// Paging a search returns every match exactly once; Query narrows Mine.
func TestListQueryPagesAndMine(t *testing.T) {
	f := setup(t, nil)
	want := []string{}
	for i := 0; i < 7; i++ {
		title := fmt.Sprint("任务 ", i)
		if i%2 == 0 {
			title = fmt.Sprint("报告 ", i)
		}
		d, e := f.tasks.Create(f.ctx, f.owner, fmt.Sprint("create-", i), taskcommand.Create{ProjectID: "private", Title: title, Goal: "goal"})
		if e != nil {
			t.Fatal(e)
		}
		if i%2 == 0 {
			want = append(want, d.Task.ID)
		}
	}
	seen, cursor := []string{}, ""
	for {
		rows, next, e := f.query.List(f.ctx, f.owner, taskview.ListFilter{Query: "报告", Limit: 2, Cursor: cursor})
		if e != nil {
			t.Fatal(e)
		}
		for _, r := range rows {
			if slices.Contains(seen, r.Task.ID) {
				t.Fatal("task on two pages", r.Task.ID)
			}
			seen = append(seen, r.Task.ID)
		}
		if next == "" {
			break
		}
		cursor = next
	}
	slices.Sort(seen)
	if slices.Sort(want); !slices.Equal(seen, want) {
		t.Fatal("paged search", seen, want)
	}
	mine, _, e := f.query.List(f.ctx, f.owner, taskview.ListFilter{Mine: true})
	if e != nil {
		t.Fatal(e)
	}
	expect := []string{}
	for _, r := range mine {
		if strings.Contains(r.Task.Title, "报告") {
			expect = append(expect, r.Task.ID)
		}
	}
	slices.Sort(expect)
	got, _, e := f.query.List(f.ctx, f.owner, taskview.ListFilter{Mine: true, Query: "报告"})
	if e != nil || !slices.Equal(rowIDs(got), expect) || len(expect) == 0 {
		t.Fatal("mine search", rowIDs(got), expect, e)
	}
}
