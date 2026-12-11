package scenario_test

import (
	"errors"
	"testing"

	"github.com/lengzhao/taskloom/cap/acceptance"
	"github.com/lengzhao/taskloom/cap/delivery"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/taskcommand"
)

// The title only names the task: renaming it after a result was submitted
// keeps the basis, so the result stays valid and can still be accepted.
func TestTitleEditKeepsBasis(t *testing.T) {
	f := setup(t, nil)
	d := f.create(t)
	s := f.open(t, d)
	s, e := f.results.Submit(f.ctx, f.agent, "submit", delivery.Submit{TaskID: d.Task.ID, ExecutionID: s.Execution.ID, Body: "result"})
	if e != nil || s.Position.State != "accepting" {
		t.Fatal("submit", s.Position, e)
	}
	submitted := *s.Result
	edited, e := f.tasks.Rename(f.ctx, f.owner, "rename", taskcommand.Rename{TaskID: d.Task.ID, Title: "renamed", SeenTitle: d.Task.Title})
	if e != nil {
		t.Fatal("rename", e)
	}
	if last := edited.Commits[len(edited.Commits)-1]; last.Kind != "task.renamed" || last.Body != "renamed" {
		t.Fatal("rename not on the timeline as its own kind", last)
	}
	if edited.Task.Title != "renamed" || edited.Task.BasisVersion != d.Task.BasisVersion {
		t.Fatal("rename changed the basis", edited.Task)
	}
	if edited.Position.State != "accepting" || edited.Position.Waiting != "等待负责人验收" || edited.Result == nil || edited.Result.CommitID != submitted.CommitID {
		t.Fatal("rename invalidated the result", edited.Position, edited.Result)
	}
	if !edited.Execution.Writable {
		t.Fatal("rename fenced the execution", edited.Execution)
	}
	done, e := f.results.Review(f.ctx, f.owner, "approve", acceptance.Decision{TaskID: d.Task.ID, Verdict: acceptance.Verdict{CommitID: submitted.CommitID, Outcome: "approved"}})
	if e != nil || done.Position.Status != "completed" {
		t.Fatal("accept after rename", done.Position, e)
	}
}

// The goal is part of the basis: changing it advances the version and the
// result on the old one no longer counts.
func TestGoalEditBumpsBasis(t *testing.T) {
	f := setup(t, nil)
	d := f.create(t)
	s := f.open(t, d)
	s, e := f.results.Submit(f.ctx, f.agent, "submit", delivery.Submit{TaskID: d.Task.ID, ExecutionID: s.Execution.ID, Body: "result"})
	if e != nil {
		t.Fatal("submit", e)
	}
	submitted := *s.Result
	edited, e := f.tasks.Edit(f.ctx, f.owner, "regoal", taskcommand.Edit{TaskID: d.Task.ID, Goal: "new goal", Criteria: "criteria", BasisVersion: d.Task.BasisVersion})
	if e != nil {
		t.Fatal("edit", e)
	}
	if edited.Task.BasisVersion != d.Task.BasisVersion+1 {
		t.Fatal("goal edit kept the basis", edited.Task.BasisVersion)
	}
	if edited.Position.State != "executing" {
		t.Fatal("old result still counts", edited.Position)
	}
	if _, e = f.results.Review(f.ctx, f.owner, "approve", acceptance.Decision{TaskID: d.Task.ID, Verdict: acceptance.Verdict{CommitID: submitted.CommitID, Outcome: "approved"}}); e == nil {
		t.Fatal("stale result accepted")
	}
}

// A task states what it should achieve from the start: an empty or blank
// goal is a validation error, not a task waiting for one.
func TestCreateRequiresGoal(t *testing.T) {
	f := setup(t, nil)
	for _, goal := range []string{"", "  \n\t"} {
		_, e := f.tasks.Create(f.ctx, f.owner, "create-"+goal, taskcommand.Create{Title: "task", Goal: goal})
		var in *fault.Error
		if !errors.Is(e, fault.ErrInput) || !errors.As(e, &in) || in.Field != "Goal" {
			t.Fatalf("goal %q: %v", goal, e)
		}
	}
}

// Criteria are part of the basis as well.
func TestCriteriaEditBumpsBasis(t *testing.T) {
	f := setup(t, nil)
	d := f.create(t)
	edited, e := f.tasks.Edit(f.ctx, f.owner, "recriteria", taskcommand.Edit{TaskID: d.Task.ID, Goal: "goal", Criteria: "stricter", BasisVersion: d.Task.BasisVersion})
	if e != nil || edited.Task.BasisVersion != d.Task.BasisVersion+1 || edited.Task.Criteria != "stricter" {
		t.Fatal("criteria edit", edited.Task, e)
	}
}

// Two people start from the same page: a rename made from a stale title is
// refused, and a requirements edit never carries a title, so it cannot
// revert a rename.
func TestConcurrentRenameAndEdit(t *testing.T) {
	f := setup(t, nil)
	d := f.create(t)
	if _, e := f.tasks.Rename(f.ctx, f.owner, "first", taskcommand.Rename{TaskID: d.Task.ID, Title: "first", SeenTitle: d.Task.Title}); e != nil {
		t.Fatal(e)
	}
	if _, e := f.tasks.Rename(f.ctx, f.owner, "second", taskcommand.Rename{TaskID: d.Task.ID, Title: "second", SeenTitle: d.Task.Title}); !errors.Is(e, fault.ErrConflict) {
		t.Fatal("stale rename accepted", e)
	}
	edited, e := f.tasks.Edit(f.ctx, f.owner, "goal", taskcommand.Edit{TaskID: d.Task.ID, Goal: "new goal", Criteria: "criteria", BasisVersion: d.Task.BasisVersion})
	if e != nil || edited.Task.Title != "first" || edited.Task.Goal != "new goal" {
		t.Fatal("goal edit reverted the rename", edited.Task, e)
	}
	if _, e = f.tasks.Rename(f.ctx, f.owner, "blank", taskcommand.Rename{TaskID: d.Task.ID, Title: "  ", SeenTitle: "first"}); !errors.Is(e, fault.ErrInput) {
		t.Fatal("blank title accepted", e)
	}
}
