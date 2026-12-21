package scenario_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/lengzhao/pluginkit/build"
	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/changes"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/cap/taskview"
)

func TestExplicitWait(t *testing.T) {
	f := setup(t, nil)
	a, b, c := f.named(t, "a"), f.named(t, "b"), f.named(t, "c")
	f.open(t, a)
	edit := func(token, key, id string, version int64, clear bool, ids ...string) error {
		in := taskcommand.WaitEdit{TaskID: id, Tasks: ids, Clear: clear, ExpectedVersion: &version}
		if !clear {
			in.Reason = "等验证"
		}
		return f.tasks.Wait(f.ctx, token, key, in)
	}
	guest := f.human(t, "guest")
	hidden, err := f.tasks.Create(f.ctx, guest, "hidden", taskcommand.Create{ProjectID: f.testProject(t, guest, "external"), Title: "hidden", Goal: "hidden"})
	if err != nil {
		t.Fatal(err)
	}
	if err := edit(f.agent, "hidden", a.Task.ID, 0, false, hidden.Task.ID); !errors.Is(err, az.ErrForbidden) {
		t.Fatal(err)
	}
	if err := edit(f.agent, "one", a.Task.ID, 0, false); err != nil {
		t.Fatal(err)
	}
	if err := edit(f.owner, "stale", a.Task.ID, 0, true); !errors.Is(err, fault.ErrConflict) {
		t.Fatal(err)
	}
	if err := edit(f.owner, "clear", a.Task.ID, 1, true); err != nil {
		t.Fatal(err)
	}
	if err := edit(f.owner, "both", a.Task.ID, 2, false, b.Task.ID, c.Task.ID); err != nil {
		t.Fatal(err)
	}
	v, e := f.query.Read(f.ctx, f.agent, a.Task.ID, taskview.TimelineFilter{})
	if e != nil || v.ForMe || v.Wait == nil || v.Wait.Hidden != 0 || len(v.Wait.Tasks) != 2 {
		t.Fatal(e, v.Wait)
	}
	f.finishTask(t, b.Task.ID)
	if f.read(t, a.Task.ID).Wait == nil {
		t.Fatal("released early")
	}
	feed, _ := build.GetByID[changes.Feed](f.graph, "changes")
	page, e := feed.Changes(f.ctx, f.agent, "")
	if e != nil {
		t.Fatal(e)
	}
	f.finishTask(t, c.Task.ID)
	if s := f.read(t, a.Task.ID); s.Wait != nil || s.WaitVersion != 4 {
		t.Fatal(s.State)
	}
	page, e = feed.Changes(f.ctx, f.agent, page.Cursor)
	if e != nil {
		t.Fatal(e)
	}
	for _, x := range page.Changes {
		if x.TaskID == a.Task.ID && x.Action == "ready" && x.Sequence > 0 {
			return
		}
	}
	t.Fatal(page)
}

func TestWaitCycleCancellationAndReassignment(t *testing.T) {
	f := setup(t, nil)
	a, b := f.named(t, "a"), f.named(t, "b")
	assign := func(id, who string) {
		if _, err := f.ex.Assign(f.ctx, f.owner, "assign-"+id+who, execution.Assignment{TaskID: id, Subject: who}); err != nil {
			t.Fatal(err)
		}
	}
	assign(a.Task.ID, "agent")
	assign(b.Task.ID, "agent")
	edit := func(id string, version int64, ids ...string) error {
		return f.tasks.Wait(f.ctx, f.owner, id+fmt.Sprint(version), taskcommand.WaitEdit{TaskID: id, Reason: "waiting", ExpectedVersion: &version, Tasks: ids})
	}
	if err := edit(a.Task.ID, 0, b.Task.ID); err != nil {
		t.Fatal(err)
	}
	if err := edit(b.Task.ID, 0, a.Task.ID); !errors.Is(err, fault.ErrConflict) {
		t.Fatal("cycle accepted", err)
	}
	if _, err := f.controls.Cancel(f.ctx, f.owner, "cancel", flow.Cancel{TaskID: b.Task.ID}); err != nil {
		t.Fatal(err)
	}
	if v := f.read(t, a.Task.ID); v.Wait != nil || v.WaitVersion != 2 {
		t.Fatal(v.State)
	}
	if err := edit(a.Task.ID, 2); err != nil {
		t.Fatal(err)
	}
	assign(a.Task.ID, "owner")
	if v := f.read(t, a.Task.ID); v.Wait != nil || v.WaitVersion != 4 {
		t.Fatal(v.State)
	}
}
