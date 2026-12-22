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
	s, e := qs.Ask(f.ctx, f.agent, "ask", question.Ask{TaskID: d.Task.ID, Body: "CSV 还是 Excel？"})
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
	if _, e := qs.Ask(f.ctx, f.agent, "ask-owner", question.Ask{TaskID: d.Task.ID, Body: "给谁？"}); e != nil {
		t.Fatal(e)
	}
	s, e := qs.Ask(f.ctx, f.agent, "ask-expert", question.Ask{TaskID: d.Task.ID, Body: "接口对吗？", Addressee: "expert"})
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

func TestOwnerHandlerSubmitClosesOwnQuestions(t *testing.T) {
	f := setup(t, nil)
	qs := f.questions()
	expert := f.human(t, "expert")
	d := f.create(t)
	s, e := f.ex.Assign(f.ctx, f.owner, "self", execution.Assignment{TaskID: d.Task.ID, Subject: "owner"})
	if e != nil {
		t.Fatal(e)
	}
	v := *s.Execution
	if e = f.tasks.SetParticipant(f.ctx, f.owner, "add-expert", taskcommand.Participation{TaskID: d.Task.ID, Subject: "expert", Present: true}); e != nil {
		t.Fatal(e)
	}
	s, e = qs.Ask(f.ctx, expert, "ask-owner", question.Ask{TaskID: d.Task.ID, Body: "要不要顺便改文档？"})
	if e != nil {
		t.Fatal(e)
	}
	mine := s.Questions[0]
	s, e = qs.Ask(f.ctx, f.owner, "ask-expert", question.Ask{TaskID: d.Task.ID, Body: "接口对吗？", Addressee: "expert"})
	if e != nil || len(s.Questions) != 2 {
		t.Fatal(s.Questions, e)
	}
	s, e = f.results.Submit(f.ctx, f.owner, "submit", delivery.Submit{TaskID: d.Task.ID, ExecutionID: v.ID, Body: "done myself"})
	if e != nil || s.Position.Status != "active" || len(s.Questions) != 1 || s.Questions[0].Addressee != "expert" {
		t.Fatal("owner's question not closed, or others' released", s.Position, s.Questions, e)
	}
	c, e := f.commits.List(f.ctx, "t", d.Task.ID, 0, 100)
	if e != nil {
		t.Fatal(e)
	}
	closed := false
	for _, x := range c {
		closed = closed || (x.Kind == question.KindClosed && x.RefID == mine.CommitID && x.Body == "负责人完成任务时关闭" && x.Author == "owner")
	}
	if !closed {
		t.Fatal("closing commit missing")
	}
	if s, e = qs.Answer(f.ctx, expert, "answer", question.Answer{TaskID: d.Task.ID, QuestionID: s.Questions[0].ID, Body: "对"}); e != nil || s.Position.Status != "completed" {
		t.Fatal("answer did not complete", s.Position, e)
	}
}

// A third party's open question keeps an approved task active. The verdict
// must still be final for this owner, even if an old tab sends another one.
func TestApprovalWhileWaitingIsFinalForOwner(t *testing.T) {
	f := setup(t, nil)
	expert := f.human(t, "expert")
	next := f.human(t, "next")
	d := f.create(t)
	id := d.Task.ID
	work := f.open(t, d)
	q, err := f.questions().Ask(f.ctx, f.agent, "ask", question.Ask{TaskID: id, Body: "verify", Addressee: "expert"})
	if err != nil {
		t.Fatal(err)
	}
	r, err := f.results.Submit(f.ctx, f.agent, "submit", delivery.Submit{TaskID: id, ExecutionID: work.Execution.ID, Body: "done"})
	if err != nil {
		t.Fatal(err)
	}
	checkReviewList := func(token string, want int) {
		t.Helper()
		rows, _, err := f.query.List(f.ctx, token, taskview.ListFilter{Reviewable: true, Limit: 1})
		if err != nil || len(rows) != want || want > 0 && rows[0].Task.ID != id {
			t.Fatal(rows, err)
		}
	}
	checkReviewList(f.owner, 1)
	checkReviewList(f.agent, 0)
	assertSplit(t, f, f.owner, id, false)
	decision := acceptance.Decision{TaskID: id, Verdict: acceptance.Verdict{CommitID: r.Result.CommitID, Outcome: acceptance.OutcomeApproved}}
	for i := 0; i < 2; i++ {
		a, err := f.results.Review(f.ctx, f.owner, "approve", decision)
		if err != nil || a.CanReview || a.NextActor != taskview.ActorAddressee || a.Review.Outcome != acceptance.OutcomeApproved {
			t.Fatalf("approval or replay %d: CanReview=%v next=%v err=%v", i, a.CanReview, a.NextActor, err)
		}
	}
	assertSplit(t, f, f.owner, id, false)
	checkReviewList(f.owner, 0)
	for _, outcome := range []string{acceptance.OutcomeApproved, acceptance.OutcomeRejected} {
		stale := decision
		stale.Outcome, stale.Reason = outcome, "stale"
		if _, err = f.results.Review(f.ctx, f.owner, "late-"+outcome, stale); !errors.Is(err, fault.ErrConflict) {
			t.Fatalf("late %s: %v", outcome, err)
		}
	}
	if _, err = f.tasks.Create(f.ctx, f.owner, "split", taskcommand.Create{ParentID: id, Title: "child", Goal: "g"}); !errors.Is(err, fault.ErrConflict) {
		t.Fatalf("split: %v", err)
	}
	if _, err = f.ownership(t).Handover(f.ctx, f.owner, "handover", taskcommand.Handover{TaskID: id, SeenOwner: "owner", Owner: "next"}); err != nil {
		t.Fatal(err)
	}
	if _, err = f.questions().Answer(f.ctx, expert, "answer", question.Answer{TaskID: id, QuestionID: q.Questions[0].ID, Body: "yes"}); err != nil {
		t.Fatal(err)
	}
	view, err := f.query.Read(f.ctx, next, id, taskview.TimelineFilter{})
	if err != nil || !view.CanReview || view.NextActor != taskview.ActorReviewer || view.Review.Outcome != acceptance.OutcomePending || view.Review.Reviewer != "next" {
		t.Fatalf("handover review=%+v next=%v err=%v", view.Review, view.NextActor, err)
	}
	if done, err := f.results.Review(f.ctx, next, "new-approval", decision); err != nil || done.Position.Status != "completed" {
		t.Fatal(done.Position, err)
	}
}
