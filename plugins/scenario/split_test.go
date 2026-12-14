package scenario_test

import (
	"errors"
	"testing"

	"github.com/lengzhao/taskloom/cap/taskview"

	"github.com/lengzhao/taskloom/cap/acceptance"
	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/delivery"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/taskcommand"
)

// An executing Agent splits its task: the subtask goes to any human owner,
// and the original execution can submit once the child has finished.
func TestAgentSplitsTaskItExecutes(t *testing.T) {
	f := setup(t, nil)
	lead := f.human(t, "lead")
	parent := f.create(t)
	work := f.open(t, parent).Execution.ID
	// The Agent asks for the owner's review of this step.
	in := taskcommand.Create{Title: "part", Goal: "goal", Criteria: "criteria", ParentID: parent.Task.ID, Owner: "lead", Acceptance: flow.AcceptanceManual}
	ref, e := f.tasks.Commands.Create(f.ctx, f.agent, "split", in)
	if e != nil {
		t.Fatal(e)
	}
	if again, e := f.tasks.Commands.Create(f.ctx, f.agent, "split", in); e != nil || again.TaskID != ref.TaskID {
		t.Fatal("replay created another subtask", again, e)
	}
	child, e := f.query.Read(f.ctx, lead, ref.TaskID, taskview.TimelineFilter{})
	if e != nil || child.Task.Owner != "lead" {
		t.Fatal("subtask not owned by the named person", child.Task.Owner, e)
	}
	if _, e = f.query.Read(f.ctx, f.agent, ref.TaskID, taskview.TimelineFilter{}); e != nil {
		t.Fatal("splitting Agent cannot follow its subtask", e)
	}
	v, e := f.exStore.Current(f.ctx, "t", parent.Task.ID)
	if e != nil || v.ID != work || !v.Writable {
		t.Fatal("author's execution did not follow its own change", v, e)
	}
	if e = f.comment(f.agent, "still-mine", parent.Task.ID); e != nil {
		t.Fatal("author fenced by its own change", e)
	}
	if _, e = f.results.Submit(f.ctx, f.agent, "early", delivery.Submit{TaskID: parent.Task.ID, ExecutionID: work, Body: "early"}); !errors.Is(e, fault.ErrConflict) {
		t.Fatal("parent delivered before its required subtask", e)
	}

	// The subtask's owner decides who handles it.
	if _, e = f.ex.Assign(f.ctx, lead, "assign-part", execution.Assignment{TaskID: ref.TaskID, Subject: "agent"}); e != nil {
		t.Fatal(e)
	}
	s, e := f.ex.Open(f.ctx, f.agent, "open-part", execution.Open{TaskID: ref.TaskID})
	if e != nil {
		t.Fatal(e)
	}
	if s, e = f.results.Submit(f.ctx, f.agent, "submit-part", delivery.Submit{TaskID: ref.TaskID, ExecutionID: s.Execution.ID, Body: "part done"}); e != nil {
		t.Fatal(e)
	}
	if _, e = f.results.Review(f.ctx, lead, "review-part", acceptance.Decision{TaskID: ref.TaskID, Verdict: acceptance.Verdict{CommitID: s.Result.CommitID, Outcome: acceptance.OutcomeApproved}}); e != nil {
		t.Fatal(e)
	}
	if _, e = f.results.Submit(f.ctx, f.agent, "submit", delivery.Submit{TaskID: parent.Task.ID, ExecutionID: work, Body: "all done"}); e != nil {
		t.Fatal("parent execution could not deliver after the subtask completed", e)
	}
}

// Only the Agent holding the task's current execution may split it, and only
// to a human owner.
func TestAgentSplitGuards(t *testing.T) {
	f := setup(t, nil)
	f.human(t, "lead")
	parent := f.create(t)
	split := func(token, key string, in taskcommand.Create) error {
		if in.Title == "" {
			in.Title, in.Goal, in.Criteria = "part", "goal", "criteria"
		}
		_, e := f.tasks.Commands.Create(f.ctx, token, key, in)
		return e
	}
	if e := split(f.agent, "unrelated", taskcommand.Create{ParentID: parent.Task.ID}); !errors.Is(e, az.ErrForbidden) {
		t.Fatal("Agent split a task it does not take part in", e)
	}
	if _, e := f.ex.Assign(f.ctx, f.owner, "assign", execution.Assignment{TaskID: parent.Task.ID, Subject: "agent"}); e != nil {
		t.Fatal(e)
	}
	if e := split(f.agent, "unclaimed", taskcommand.Create{ParentID: parent.Task.ID}); !errors.Is(e, fault.ErrConflict) {
		t.Fatal("Agent split a task before claiming it", e)
	}
	work, e := f.ex.Open(f.ctx, f.agent, "open", execution.Open{TaskID: parent.Task.ID})
	if e != nil {
		t.Fatal(e)
	}
	for _, owner := range []string{"agent", "nobody"} {
		if e := split(f.agent, "owner-"+owner, taskcommand.Create{ParentID: parent.Task.ID, Owner: owner}); !errors.Is(e, fault.ErrInput) {
			t.Fatal("subtask owner must be an active person", owner, e)
		}
	}
	ref, e := f.tasks.Commands.Create(f.ctx, f.agent, "side", taskcommand.Create{Title: "side", Goal: "g", Criteria: "c", ParentID: parent.Task.ID})
	if e != nil {
		t.Fatal(e)
	}
	child, e := f.query.Read(f.ctx, f.owner, ref.TaskID, taskview.TimelineFilter{})
	if e != nil || child.Task.Owner != "owner" {
		t.Fatal("child owner defaults to parent owner", child.Task.Owner, e)
	}

	if e = split(f.owner, "owner-split", taskcommand.Create{ParentID: parent.Task.ID, Owner: "lead"}); e != nil {
		t.Fatal(e)
	}
	if _, e = f.results.Submit(f.ctx, f.agent, "stale", delivery.Submit{TaskID: parent.Task.ID, ExecutionID: work.Execution.ID, Body: "x"}); !errors.Is(e, fault.ErrConflict) {
		t.Fatal("submitted with active children", e)
	}
	if e = split(f.agent, "still-active", taskcommand.Create{ParentID: parent.Task.ID}); e != nil {
		t.Fatal("current execution failed to split", e)
	}

	// Another instance of the same Agent that is not the current execution cannot split either.
	other := f.credential(t, "agent", "second")
	if e = split(other, "other-instance", taskcommand.Create{ParentID: parent.Task.ID}); !errors.Is(e, fault.ErrConflict) {
		t.Fatal("an instance without the execution split the task", e)
	}
}
