package scenario_test

import (
	"errors"
	"testing"

	"github.com/lengzhao/taskloom/cap/acceptance"
	"github.com/lengzhao/taskloom/cap/delivery"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/cap/taskview"
)

func TestSnapshotExplainsBlockedActionsAndNextActor(t *testing.T) {
	f := setup(t, nil)
	d := f.create(t)
	asAgent := func() taskview.Snapshot {
		t.Helper()
		s, e := f.query.Read(f.ctx, f.agent, d.Task.ID, taskview.TimelineFilter{})
		if e != nil {
			t.Fatal(e)
		}
		return s.Snapshot
	}
	s := f.read(t, d.Task.ID)
	if s.NextActor != taskview.ActorOwner || s.Blocked != nil {
		t.Fatal("unassigned task should wait on owner without agent hints", s.NextActor, s.Blocked)
	}
	s, e := f.ex.Assign(f.ctx, f.owner, "assign", execution.Assignment{TaskID: d.Task.ID, Subject: "agent"})
	if e != nil {
		t.Fatal(e)
	}
	if s = f.read(t, d.Task.ID); s.NextActor != taskview.ActorAssignee {
		t.Fatal("assigned task should wait on agent", s.NextActor)
	}
	if a := asAgent(); !a.CanOpen || a.Blocked != nil {
		t.Fatal("assigned agent can open", a.Blocked)
	}
	if _, e = f.ex.Open(f.ctx, f.agent, "open", execution.Open{TaskID: d.Task.ID, BasisVersion: d.Task.BasisVersion}); e != nil {
		t.Fatal(e)
	}
	a := asAgent()
	if !a.CanSubmit || a.Blocked[taskview.ActionOpen].Code != fault.CodeExecutionInProgress || a.NextActor != taskview.ActorAssignee {
		t.Fatal("running execution", a.CanSubmit, a.Blocked, a.NextActor)
	}
	v := *a.Execution
	if _, e = f.results.Submit(f.ctx, f.agent, "submit", delivery.Submit{TaskID: d.Task.ID, ExecutionID: v.ID, Body: "done"}); e != nil {
		t.Fatal(e)
	}
	if s = f.read(t, d.Task.ID); !s.CanReview || s.NextActor != taskview.ActorReviewer || s.Blocked != nil {
		t.Fatal("owner reviews pending result", s.CanReview, s.NextActor, s.Blocked)
	}
	if a = asAgent(); a.CanReview || a.Blocked[taskview.ActionReview].Code != fault.CodeNotReviewer {
		t.Fatal("agent cannot review", a.Blocked)
	}
	if s, e = f.controls.Cancel(f.ctx, f.owner, "cancel", flow.Cancel{TaskID: d.Task.ID}); e != nil {
		t.Fatal(e)
	}
	// The run is fenced and nothing waits on anyone.
	if a = asAgent(); a.NextActor != "" || a.CanSubmit || a.Blocked[taskview.ActionSubmit].Code != fault.CodeTaskNotActive {
		t.Fatal("cancelled task", a.NextActor, a.Blocked)
	}
}

func TestInboxListsOnlyTasksWaitingOnCaller(t *testing.T) {
	f := setup(t, nil)
	d := f.create(t)
	other, e := f.tasks.Create(f.ctx, f.owner, "create-other", taskcommand.Create{Title: "other", Goal: "goal", Criteria: "criteria"})
	if e != nil {
		t.Fatal(e)
	}
	inbox := func(token string) map[string]taskview.Actor {
		t.Helper()
		items, e := inbox(f.ctx, f.query, token, nil)
		if e != nil {
			t.Fatal(e)
		}
		out := map[string]taskview.Actor{}
		for _, v := range items {
			out[v.TaskID] = v.NextActor
		}
		return out
	}
	if got := inbox(f.owner); got[d.Task.ID] != taskview.ActorOwner || got[other.Task.ID] != taskview.ActorOwner {
		t.Fatal("owner should see unassigned tasks", got)
	}
	if got := inbox(f.agent); len(got) != 0 {
		t.Fatal("agent without assignment sees nothing", got)
	}
	s := f.open(t, d)
	if got := inbox(f.owner); len(got) != 1 || got[other.Task.ID] != taskview.ActorOwner {
		t.Fatal("running task leaves owner inbox", got)
	}
	if got := inbox(f.agent); len(got) != 1 || got[d.Task.ID] != taskview.ActorAssignee {
		t.Fatal("agent sees only its running task", got)
	}
	v := s.Execution
	if s, e = f.results.Submit(f.ctx, f.agent, "submit", delivery.Submit{TaskID: d.Task.ID, ExecutionID: v.ID, Body: "done"}); e != nil {
		t.Fatal(e)
	}
	if got := inbox(f.owner); got[d.Task.ID] != taskview.ActorReviewer {
		t.Fatal("reviewer sees pending review", got)
	}
	if got := inbox(f.agent); len(got) != 0 {
		t.Fatal("agent waits while review is pending", got)
	}
	s = f.read(t, d.Task.ID)
	if _, e = f.controls.Cancel(f.ctx, f.owner, "cancel", flow.Cancel{TaskID: d.Task.ID}); e != nil {
		t.Fatal(e)
	}
	if got := inbox(f.agent); len(got) != 0 {
		t.Fatal("cancelled task should leave the agent inbox", got)
	}
	if got := inbox(f.owner); got[d.Task.ID] != "" {
		t.Fatal("cancelled task is not the owner's to handle", got)
	}
}

func TestRejectionRequiresReason(t *testing.T) {
	f := setup(t, nil)
	d := f.create(t)
	s := f.open(t, d)
	v := s.Execution
	s, e := f.results.Submit(f.ctx, f.agent, "submit", delivery.Submit{TaskID: d.Task.ID, ExecutionID: v.ID, Body: "done"})
	if e != nil {
		t.Fatal(e)
	}
	verdict := func(key, reason string) error {
		s = f.read(t, d.Task.ID)
		in := acceptance.Decision{TaskID: d.Task.ID}
		in.CommitID, in.Outcome, in.Reason = s.Result.CommitID, "rejected", reason
		_, e := f.results.Review(f.ctx, f.owner, key, in)
		return e
	}
	for _, blank := range []string{"", "  \n"} {
		if e = verdict("reject-blank-"+blank, blank); !errors.Is(e, fault.ErrInput) {
			t.Fatal("blank rejection reason accepted", e)
		}
	}
	if s = f.read(t, d.Task.ID); s.Review == nil || s.Review.Outcome != "pending" {
		t.Fatal("refused rejection changed the review", s.Review)
	}
	if e = verdict("reject", "补充错误处理"); e != nil {
		t.Fatal(e)
	}
}

// After approval nothing waits on the agent: the task is complete.
func TestApprovedTaskLeavesTheAgentInbox(t *testing.T) {
	f := setup(t, nil)
	d := f.create(t)
	s := f.open(t, d)
	v := s.Execution
	s, e := f.results.Submit(f.ctx, f.agent, "submit", delivery.Submit{TaskID: d.Task.ID, ExecutionID: v.ID, Body: "done"})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.results.Review(f.ctx, f.owner, "approve", acceptance.Decision{TaskID: d.Task.ID, Verdict: acceptance.Verdict{CommitID: s.Result.CommitID, Outcome: "approved"}}); e != nil {
		t.Fatal(e)
	}
	if s = f.read(t, d.Task.ID); s.Position.Status != "completed" || s.NextActor != "" {
		t.Fatal("approved task", s.Position.Status, s.NextActor)
	}
	if items, e := inbox(f.ctx, f.query, f.agent, nil); e != nil || len(items) != 0 {
		t.Fatal("agent inbox should be empty", items, e)
	}
}

func TestAttentionTracksClaimAndDistinctRejectedResults(t *testing.T) {
	f := setup(t, nil)
	d := f.create(t)
	id := d.Task.ID
	check := func(claim bool, rejected int) {
		t.Helper()
		rows, _, err := f.query.List(f.ctx, f.owner, taskview.ListFilter{IDs: []string{id}})
		if err != nil || len(rows) != 1 || rows[0].NeedsClaim != claim || rows[0].RejectedResults != rejected {
			t.Fatal(rows, err)
		}
	}
	check(false, 0)
	if _, err := f.ex.Assign(f.ctx, f.owner, "assign", execution.Assignment{TaskID: id, Subject: "agent"}); err != nil {
		t.Fatal(err)
	}
	check(true, 0)
	s, err := f.ex.Open(f.ctx, f.agent, "open", execution.Open{TaskID: id, BasisVersion: d.Task.BasisVersion})
	if err != nil {
		t.Fatal(err)
	}
	check(false, 0)
	for i, k := range []string{"first", "second"} {
		result, err := f.results.Submit(f.ctx, f.agent, "submit-"+k, delivery.Submit{TaskID: id, ExecutionID: s.Execution.ID, Body: k})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.results.Review(f.ctx, f.owner, "reject-"+k, acceptance.Decision{TaskID: id, CommitID: result.Result.CommitID, Outcome: acceptance.OutcomeRejected, Reason: "revise"}); err != nil {
			t.Fatal(err)
		}
		check(false, i+1)
	}
}

func TestReviewedResultOnOldBasisCannotBeReviewedAgain(t *testing.T) {
	f := setup(t, nil)
	d := f.create(t)
	id := d.Task.ID
	s := f.open(t, d)
	r, err := f.results.Submit(f.ctx, f.agent, "submit", delivery.Submit{TaskID: id, ExecutionID: s.Execution.ID, Body: "done"})
	if err != nil {
		t.Fatal(err)
	}
	decision := acceptance.Decision{TaskID: id, Verdict: acceptance.Verdict{CommitID: r.Result.CommitID, Outcome: acceptance.OutcomeRejected, Reason: "revise"}}
	if _, err = f.results.Review(f.ctx, f.owner, "reject", decision); err != nil {
		t.Fatal(err)
	}
	if _, err = f.tasks.Edit(f.ctx, f.owner, "edit", taskcommand.Edit{TaskID: id, Goal: "new goal", BasisVersion: d.Task.BasisVersion}); err != nil {
		t.Fatal(err)
	}
	v := f.read(t, id)
	if v.CanReview || v.Blocked[taskview.ActionReview].Code != fault.CodeBasisChanged {
		t.Errorf("CanReview=%v blocked=%v", v.CanReview, v.Blocked)
	}
	var conflict *fault.Error
	if _, err = f.results.Review(f.ctx, f.owner, "again", decision); !errors.Is(err, fault.ErrConflict) || !errors.As(err, &conflict) || conflict.Code != fault.CodeBasisChanged {
		t.Fatal(err)
	}
}
