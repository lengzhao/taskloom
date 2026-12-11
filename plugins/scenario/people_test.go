package scenario_test

import (
	"errors"
	"testing"

	"github.com/lengzhao/taskloom/cap/acceptance"
	"github.com/lengzhao/taskloom/cap/delivery"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/question"
	"github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/cap/taskview"
)

// A person handling the task keeps working when the requirements change: the
// same edit starts their execution on the new basis, so they submit at once.
func TestBasisChangeRestartsHumanExecution(t *testing.T) {
	f := setup(t, nil)
	worker := f.human(t, "worker")
	d := f.create(t)
	s, e := f.ex.Assign(f.ctx, f.owner, "assign", execution.Assignment{TaskID: d.Task.ID, Subject: "worker"})
	if e != nil {
		t.Fatal(e)
	}
	old := *s.Execution
	first, e := f.results.Submit(f.ctx, worker, "first", delivery.Submit{TaskID: d.Task.ID, ExecutionID: old.ID, Body: "first"})
	if e != nil || first.Position.State != "accepting" {
		t.Fatal("first result", first.Position, e)
	}
	edited, e := f.tasks.Edit(f.ctx, f.owner, "regoal", taskcommand.Edit{TaskID: d.Task.ID, Goal: "new goal", Criteria: "criteria", BasisVersion: d.Task.BasisVersion})
	if e != nil {
		t.Fatal(e)
	}
	v := edited.Execution
	if v == nil || v.ID == old.ID || !v.Writable || v.Subject != "worker" || v.CredentialID != "" || v.BasisVersion != edited.Task.BasisVersion || v.RoundID != old.RoundID {
		t.Fatal("no new manual execution on the new basis", v)
	}
	if edited.Position.State != "executing" || edited.Result == nil {
		t.Fatal("old result still counts", edited.Position)
	}
	view, e := f.snap(worker, d.Task.ID)
	if e != nil || view.CanOpen || !view.CanSubmit || view.NextActor != taskview.ActorAssignee {
		t.Fatalf("worker must submit without starting again %+v %v", view, e)
	}
	if _, e = f.results.Submit(f.ctx, worker, "stale", delivery.Submit{TaskID: d.Task.ID, ExecutionID: old.ID, Body: "stale"}); !errors.Is(e, fault.ErrConflict) {
		t.Fatal("old execution submitted", e)
	}
	s, e = f.results.Submit(f.ctx, worker, "second", delivery.Submit{TaskID: d.Task.ID, ExecutionID: v.ID, Body: "second"})
	if e != nil || s.Position.State != "accepting" || s.Position.Waiting != "等待负责人验收" {
		t.Fatal("new basis submit", s.Position, e)
	}
}

// An Agent is bound to the credential that claims: a basis change leaves its
// old execution unable to submit and starts nothing in its place.
func TestBasisChangeAgentMustReclaim(t *testing.T) {
	f := setup(t, nil)
	d := f.create(t)
	s := f.open(t, d)
	old := *s.Execution
	edited, e := f.tasks.Edit(f.ctx, f.owner, "regoal", taskcommand.Edit{TaskID: d.Task.ID, Goal: "new goal", Criteria: "criteria", BasisVersion: d.Task.BasisVersion})
	if e != nil {
		t.Fatal(e)
	}
	if edited.Execution == nil || edited.Execution.ID != old.ID || edited.Execution.BasisVersion != d.Task.BasisVersion {
		t.Fatal("an execution was started for the Agent", edited.Execution)
	}
	if _, e = f.results.Submit(f.ctx, f.agent, "stale", delivery.Submit{TaskID: d.Task.ID, ExecutionID: old.ID, Body: "stale"}); !errors.Is(e, fault.ErrConflict) {
		t.Fatal("old basis submitted", e)
	}
	view, e := f.snap(f.agent, d.Task.ID)
	if e != nil || !view.CanOpen || view.CanSubmit {
		t.Fatalf("agent not told to claim again %+v %v", view, e)
	}
}

// The owner handling their own task has nothing to accept from themselves:
// their submission completes it even though acceptance is manual.
func TestOwnerHandlerSubmitCompletes(t *testing.T) {
	f := setup(t, nil)
	d := f.create(t)
	if d.Position.Acceptance != "manual" {
		t.Fatal("fixture must use manual acceptance", d.Position)
	}
	s, e := f.ex.Assign(f.ctx, f.owner, "self", execution.Assignment{TaskID: d.Task.ID, Subject: "owner"})
	if e != nil {
		t.Fatal(e)
	}
	s, e = f.results.Submit(f.ctx, f.owner, "submit", delivery.Submit{TaskID: d.Task.ID, ExecutionID: s.Execution.ID, Body: "done myself"})
	if e != nil || s.Position.Status != "completed" || s.NextActor != "" {
		t.Fatal("owner's own submission did not complete", s.Position, e)
	}
}

// Approving answers whatever the owner was asked: their open questions close
// in the same command with a recorded reason, and the task completes.
func TestOwnerAcceptClosesOwnQuestions(t *testing.T) {
	f := setup(t, nil)
	qs := f.questions()
	d := f.create(t)
	s := f.open(t, d)
	s, e := qs.Ask(f.ctx, f.agent, "ask", question.Ask{TaskID: d.Task.ID, RoundID: s.Position.RoundID, Body: "CSV 还是 Excel？"})
	if e != nil || len(s.Questions) != 1 {
		t.Fatal(s.Questions, e)
	}
	q := s.Questions[0]
	s, e = f.results.Submit(f.ctx, f.agent, "submit", delivery.Submit{TaskID: d.Task.ID, ExecutionID: s.Execution.ID, Body: "result"})
	if e != nil {
		t.Fatal(e)
	}
	s, e = f.results.Review(f.ctx, f.owner, "approve", acceptance.Decision{TaskID: d.Task.ID, Verdict: acceptance.Verdict{CommitID: s.Result.CommitID, Outcome: "approved"}})
	if e != nil || s.Position.Status != "completed" || len(s.Questions) != 0 {
		t.Fatal("approval did not close the owner's question", s.Position, s.Questions, e)
	}
	timeline, e := f.commits.List(f.ctx, "t", d.Task.ID, 0, 100)
	if e != nil {
		t.Fatal(e)
	}
	closed := false
	for _, c := range timeline {
		if c.Kind == question.KindClosed && c.RefID == q.CommitID && c.Body == "验收通过时关闭" && c.Author == "owner" {
			closed = true
		}
	}
	if !closed {
		t.Fatal("closing commit missing", timeline)
	}
}

// Only the owner's own questions close on approval: a question to someone
// else still holds completion until they answer it.
func TestAcceptKeepsOthersQuestions(t *testing.T) {
	f := setup(t, nil)
	qs := f.questions()
	expert := f.human(t, "expert")
	d := f.create(t)
	s := f.open(t, d)
	round := s.Position.RoundID
	if _, e := qs.Ask(f.ctx, f.agent, "ask-owner", question.Ask{TaskID: d.Task.ID, RoundID: round, Body: "给谁？"}); e != nil {
		t.Fatal(e)
	}
	s, e := qs.Ask(f.ctx, f.agent, "ask-expert", question.Ask{TaskID: d.Task.ID, RoundID: round, Body: "接口对吗？", Addressee: "expert"})
	if e != nil || len(s.Questions) != 2 {
		t.Fatal(s.Questions, e)
	}
	s, e = f.results.Submit(f.ctx, f.agent, "submit", delivery.Submit{TaskID: d.Task.ID, ExecutionID: s.Execution.ID, Body: "result"})
	if e != nil {
		t.Fatal(e)
	}
	s, e = f.results.Review(f.ctx, f.owner, "approve", acceptance.Decision{TaskID: d.Task.ID, Verdict: acceptance.Verdict{CommitID: s.Result.CommitID, Outcome: "approved"}})
	if e != nil {
		t.Fatal(e)
	}
	if s.Position.Status != "active" || s.Position.Waiting != "等待被提问人回答问题" || len(s.Questions) != 1 || s.Questions[0].Addressee != "expert" {
		t.Fatal("others' question no longer holds completion", s.Position, s.Questions)
	}
	if s, e = qs.Answer(f.ctx, expert, "answer", question.Answer{TaskID: d.Task.ID, QuestionID: s.Questions[0].ID, Body: "对"}); e != nil || s.Position.Status != "completed" {
		t.Fatal("answer did not release completion", s.Position, e)
	}
}
