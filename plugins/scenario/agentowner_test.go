package scenario_test

import (
	"errors"
	"slices"
	"testing"

	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/taskview"
	workspace "github.com/lengzhao/taskloom/cap/workspace"
)

// A person follows and takes over the work of their own Agents: on a task an
// active Agent of theirs takes part in they act as a participant, and while
// that Agent handles it they may hand it on, to themself too. Managing and
// accepting stay with the task's owner; nobody else gains anything.
func TestOwnerFollowsAndTakesOverOwnAgentsWork(t *testing.T) {
	f := setup(t, nil)
	lead, boss, stranger := f.human(t, "lead"), f.human(t, "boss"), f.human(t, "stranger")
	if e := f.security.Create(f.ctx, f.owner, "create-bot", identity.Principal{Tenant: "t", ID: "bot", Kind: "agent", OwnerID: "boss"}); e != nil {
		t.Fatal(e)
	}
	create := func(key string) string {
		v, e := f.tasks.Create(f.ctx, lead, key, workspace.Create{Title: key, Goal: "g", Assignee: "bot"})
		if e != nil {
			t.Fatal(e)
		}
		return v.Task.ID
	}
	id := create("for-bot")

	if !f.visible(boss, id) || f.visible(stranger, id) {
		t.Fatal("the Agent's owner, and only they, follow its task")
	}
	rows, _, e := f.query.List(f.ctx, boss, taskview.ListFilter{IDs: []string{id}})
	if e != nil || len(rows) != 1 || !slices.Equal(rows[0].Agents, []string{"bot"}) {
		t.Fatal("list row names the owner's Agent", rows, e)
	}
	if rows, _, _ = f.query.List(f.ctx, lead, taskview.ListFilter{IDs: []string{id}}); len(rows) != 1 || rows[0].Agents != nil {
		t.Fatal("rows name only the caller's own Agents", rows)
	}
	if e = f.comment(boss, "boss-hint", id); e != nil {
		t.Fatal("owner cannot guide their Agent", e)
	}
	v, _ := f.query.Read(f.ctx, boss, id, taskview.TimelineFilter{})
	if !v.CanAssign || v.CanManage || v.CanEdit {
		t.Fatal("owner hands on the work but does not manage the task", v.CanAssign, v.CanManage, v.CanEdit)
	}
	if _, e = f.tasks.Edit(f.ctx, boss, "boss-edit", workspace.Edit{TaskID: id, Title: "x", BasisVersion: v.Task.BasisVersion}); !errors.Is(e, az.ErrForbidden) {
		t.Fatal("owner of the Agent edited the task", e)
	}

	// Taking over: the owner reassigns the work to themself and handles it.
	s, e := f.ex.Assign(f.ctx, boss, "take-over", execution.Assignment{TaskID: id, Subject: "boss"})
	if e != nil || s.Assignee != "boss" {
		t.Fatal("owner could not take over", s.Assignee, e)
	}
	// The Agent no longer handles it, so its owner hands it on only as handler.
	if v, _ = f.query.Read(f.ctx, boss, id, taskview.TimelineFilter{}); !v.CanAssign {
		t.Fatal("the new handler may hand the work on")
	}

	// A deactivated Agent grants its owner nothing.
	other := create("other")
	if e = f.deactivate(t, "bot"); e != nil {
		t.Fatal(e)
	}
	if f.visible(boss, other) {
		t.Fatal("owner still reads through a deactivated Agent")
	}
	if _, e = f.ex.Assign(f.ctx, boss, "late", execution.Assignment{TaskID: other, Subject: "boss"}); !errors.Is(e, az.ErrForbidden) {
		t.Fatal("owner reassigned through a deactivated Agent", e)
	}
}
