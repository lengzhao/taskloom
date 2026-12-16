package scenario_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/lengzhao/pluginkit/build"
	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/catalog"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/taskcommand"
)

// C27: the goal tag is built in. It is listed for everyone and never edited,
// its name is reserved, and a task carries it like any other tag.
func TestGoalTag(t *testing.T) {
	f := setup(t, nil)
	c := f.catalog(t)

	tags, e := c.Tags(f.ctx, f.agent)
	if e != nil || len(tags) != 1 || tags[0].ID != catalog.GoalTagID || !tags[0].BuiltIn || tags[0].Name != catalog.GoalTagName {
		t.Fatal("built-in tag not listed", tags, e)
	}
	if v, e := c.Tag(f.ctx, f.owner, catalog.GoalTagID); e != nil || !v.BuiltIn {
		t.Fatal("built-in tag not readable", v, e)
	}
	if _, e := c.SaveTag(f.ctx, f.owner, "edit-goal", catalog.TagEdit{ID: catalog.GoalTagID, Name: "x"}); !errors.Is(e, fault.ErrConflict) {
		t.Fatal("built-in tag edited", e)
	}
	if _, e := c.SaveTag(f.ctx, f.owner, "take-name", catalog.TagEdit{Name: " 目标 "}); !errors.Is(e, fault.ErrConflict) {
		t.Fatal("reserved name taken", e)
	}
	other := f.tag(t, "x")
	if _, e := c.SaveTag(f.ctx, f.owner, "rename-to", catalog.TagEdit{ID: other.ID, Name: "目标", ExpectedVersion: other.Version}); !errors.Is(e, fault.ErrConflict) {
		t.Fatal("renamed to the reserved name", e)
	}

	// At creation by anyone, Agents included; afterwards by the owner only.
	d, e := f.tasks.Create(f.ctx, f.agent, "agent-goal", taskcommand.Create{ProjectID: "shared", Title: "g", Goal: "g", Tags: []string{catalog.GoalTagID}})
	if e != nil || !slices.Equal(d.Task.Tags, []string{catalog.GoalTagID}) {
		t.Fatal("goal at creation", d.Task.Tags, e)
	}
	plain, e := f.tasks.Create(f.ctx, f.owner, "plain", taskcommand.Create{ProjectID: "private", Title: "p", Goal: "g"})
	if e != nil || len(plain.Task.Tags) != 0 {
		t.Fatal("a new task is a goal by default", plain.Task.Tags, e)
	}
	mark := taskcommand.TagChange{TaskID: plain.Task.ID, Add: []string{catalog.GoalTagID}}
	if e = f.tasks.SetTags(f.ctx, f.agent, "agent-marks", mark); !errors.Is(e, az.ErrForbidden) {
		t.Fatal("an Agent marked a goal after creation", e)
	}
	if e = f.tasks.SetTags(f.ctx, f.owner, "mark", mark); e != nil {
		t.Fatal(e)
	}
	if !slices.Equal(f.taskTags(t, plain.Task.ID), []string{catalog.GoalTagID}) {
		t.Fatal("marking a goal changed the basis or was lost")
	}
	if e = f.tasks.SetTags(f.ctx, f.owner, "unmark", taskcommand.TagChange{TaskID: plain.Task.ID, Remove: []string{catalog.GoalTagID}}); e != nil || len(f.taskTags(t, plain.Task.ID)) != 0 {
		t.Fatal("unmark", e)
	}
}

// The goal tag counts toward a task's own limit like any other tag.
func TestGoalTagCountsOnTheTask(t *testing.T) {
	f := setup(t, nil)
	ids := []string{}
	for i := 0; i < catalog.MaxTaskTags; i++ {
		ids = append(ids, f.tag(t, fmt.Sprintf("t%d", i)).ID)
	}
	d, e := f.tasks.Create(f.ctx, f.owner, "full", taskcommand.Create{ProjectID: "private", Title: "t", Goal: "g", Tags: ids})
	if e != nil {
		t.Fatal(e)
	}
	if e = f.tasks.SetTags(f.ctx, f.owner, "eleventh", taskcommand.TagChange{TaskID: d.Task.ID, Add: []string{catalog.GoalTagID}}); !errors.Is(e, fault.ErrInput) {
		t.Fatal("an eleventh tag accepted", e)
	}
	if got := f.taskTags(t, d.Task.ID); !slices.Equal(got, ids) {
		t.Fatal("a refused change altered the task", got)
	}
}

// A space that already had an ordinary tag named 目标 keeps managing it: the
// reserved name only refuses taking the name anew.
func TestGoalTagLegacyName(t *testing.T) {
	f := setup(t, nil)
	c := f.catalog(t)
	store, ok := build.GetByID[catalog.Store](f.graph, "sql")
	if !ok {
		t.Fatal("store not built")
	}
	legacy := catalog.Tag{Tenant: f.tag(t, "x").Tenant, ID: "legacy", Name: "目标", Version: 1}
	if e := f.tx.Do(f.ctx, func(ctx context.Context) error { return store.SaveTag(ctx, legacy) }); e != nil {
		t.Fatal(e)
	}
	if _, e := c.SaveTag(f.ctx, f.owner, "archive-legacy", catalog.TagEdit{ID: "legacy", Name: "目标", Archived: true, ExpectedVersion: 1}); e != nil {
		t.Fatal("an existing tag named 目标 could not be archived", e)
	}
	if _, e := c.SaveTag(f.ctx, f.owner, "rename-legacy", catalog.TagEdit{ID: "legacy", Name: "旧目标", Archived: true, ExpectedVersion: 2}); e != nil {
		t.Fatal("an existing tag named 目标 could not be renamed", e)
	}
}
