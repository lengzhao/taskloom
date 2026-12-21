package scenario_test

import (
	"errors"
	"testing"

	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/cap/taskview"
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
		leadProject := f.testProject(t, lead, "leadProject"+key)
		v, e := f.tasks.Create(f.ctx, lead, key, taskcommand.Create{ProjectID: leadProject, Title: key, Goal: "g", Assignee: "bot"})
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
	if e != nil || len(rows) != 1 || rows[0].Joined {
		t.Fatal("the Agent's owner lists the task without joining it", rows, e)
	}
	if e = f.comment(boss, "boss-hint", id); e != nil {
		t.Fatal("owner cannot guide their Agent", e)
	}
	v, _ := f.query.Read(f.ctx, boss, id, taskview.TimelineFilter{})
	if !v.CanAssign || v.CanManage {
		t.Fatal("owner hands on the work but does not manage the task", v.CanAssign, v.CanManage)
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

func TestTemporaryProjectReadDoesNotGrantWriteOrWake(t *testing.T) {
	f := setup(t, nil)
	lead := f.human(t, "external")
	project := f.testProject(t, lead, "outside")
	create := func(key, assignee string) string {
		v, err := f.tasks.Create(f.ctx, lead, key, taskcommand.Create{ProjectID: project, Title: key, Goal: "g", Assignee: assignee})
		if err != nil {
			t.Fatal(err)
		}
		return v.Task.ID
	}
	sibling := create("sibling", "")
	if f.visible(f.agent, sibling) {
		t.Fatal("inherited admin access")
	}
	id := create("work", "agent")
	if !f.visible(f.agent, sibling) {
		t.Fatal("missing temporary read")
	}
	if err := f.comment(f.agent, "write", sibling); !errors.Is(err, az.ErrForbidden) {
		t.Fatal("read granted write", err)
	}
	v, err := f.query.Read(f.ctx, f.agent, id, taskview.TimelineFilter{})
	if err != nil || v.ForMe {
		t.Fatal("external assignment triggered automatic work", err)
	}
	if _, err = f.ex.Assign(f.ctx, lead, "transfer", execution.Assignment{TaskID: id, Subject: "external"}); err != nil {
		t.Fatal(err)
	}
	if f.visible(f.agent, sibling) {
		t.Fatal("grant survived reassignment")
	}
}
