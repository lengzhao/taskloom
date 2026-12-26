package scenario_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/lengzhao/pluginkit/build"
	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/changes"
	"github.com/lengzhao/taskloom/cap/delivery"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/question"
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
	if err := edit(f.agent, "empty", a.Task.ID, 0, false); err == nil {
		t.Fatal("empty wait accepted")
	}
	if err := edit(f.agent, "one", a.Task.ID, 0, false, b.Task.ID); err != nil {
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
	entry, err := f.commits.Get(f.ctx, "t", a.Task.ID, v.Wait.CommitID)
	if err != nil || entry.Kind != "wait.set" || !entry.CreatedAt.Equal(v.Wait.CreatedAt) {
		t.Fatal(entry, err)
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
	if _, err := f.controls.Cancel(f.ctx, f.owner, "cancel", flow.Cancel{Reason: "不再需要", TaskID: b.Task.ID}); err != nil {
		t.Fatal(err)
	}
	if v := f.read(t, a.Task.ID); v.Wait != nil || v.WaitVersion != 2 {
		t.Fatal(v.State)
	}
	if err := edit(a.Task.ID, 2, f.named(t, "extra").Task.ID); err != nil {
		t.Fatal(err)
	}
	assign(a.Task.ID, "owner")
	if v := f.read(t, a.Task.ID); v.Wait != nil || v.WaitVersion != 4 {
		t.Fatal(v.State)
	}
}

func TestWaitAndQuestionsRequireLastAnswer(t *testing.T) {
	f := setup(t, nil)
	a, b := f.named(t, "work"), f.named(t, "dep")
	f.open(t, a)
	id := a.Task.ID
	var version int64
	if err := f.tasks.Wait(f.ctx, f.agent, "wait", taskcommand.WaitEdit{TaskID: id, Tasks: []string{b.Task.ID}, ExpectedVersion: &version}); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"first", "second"} {
		if _, err := f.questions().Ask(f.ctx, f.agent, body, question.Ask{TaskID: id, Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	f.finishTask(t, b.Task.ID)
	feed, _ := build.GetByID[changes.Feed](f.graph, "changes")
	page, err := feed.Changes(f.ctx, f.agent, "")
	if err != nil {
		t.Fatal(err)
	}
	questions := f.read(t, id).Questions
	if len(questions) != 2 {
		t.Fatal(questions)
	}
	for i, q := range questions {
		if _, err = f.questions().Answer(f.ctx, f.owner, "answer"+q.ID, question.Answer{TaskID: id, QuestionID: q.ID, Body: "ok"}); err != nil {
			t.Fatal(err)
		}
		page, err = feed.Changes(f.ctx, f.agent, page.Cursor)
		if err != nil {
			t.Fatal(err)
		}
		ready := false
		for _, x := range page.Changes {
			if x.TaskID == id && x.Action == "ready" {
				ready = true
			}
		}
		if ready != (i == 1) {
			t.Fatal(i, page)
		}
	}
	if len(f.read(t, id).Questions) != 0 {
		t.Fatal("unanswered")
	}
}

func TestOwnerInputWakesBlockedParent(t *testing.T) {
	t.Run("child", func(t *testing.T) { checkOwnerWake(t, false) })
	t.Run("explicit", func(t *testing.T) { checkOwnerWake(t, true) })
}

func checkOwnerWake(t *testing.T, explicit bool) {
	t.Helper()
	f := setup(t, nil)
	a := f.named(t, "parent")
	f.open(t, a)
	id := a.Task.ID
	child, err := f.tasks.Create(f.ctx, f.owner, "child", taskcommand.Create{Title: "child", Goal: "g", ParentID: id})
	if err != nil {
		t.Fatal(err)
	}
	if explicit {
		var version int64
		if err := f.tasks.Wait(f.ctx, f.agent, "wait", taskcommand.WaitEdit{TaskID: id, Tasks: []string{child.Task.ID}, ExpectedVersion: &version}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.questions().Ask(f.ctx, f.agent, "ask", question.Ask{TaskID: id, Body: "which?"}); err != nil {
		t.Fatal(err)
	}
	q := f.read(t, id).Questions[0]
	feed, _ := build.GetByID[changes.Feed](f.graph, "changes")
	page, err := feed.Changes(f.ctx, f.agent, "")
	if err != nil {
		t.Fatal(err)
	}
	check := func(want bool) {
		t.Helper()
		page, err = feed.Changes(f.ctx, f.agent, page.Cursor)
		if err != nil {
			t.Fatal(err)
		}
		got := false
		for _, x := range page.Changes {
			if x.TaskID == id && x.Action == "ready" {
				got = true
			}
		}
		if got != want {
			t.Errorf("ready=%v: %+v", got, page)
		}
		v, e := f.query.Read(f.ctx, f.agent, id, taskview.TimelineFilter{})
		if e != nil || v.ForMe || !v.Position.WaitingOnSubtasks || (v.Wait != nil) != explicit || v.NextActor != "" {
			t.Fatal(e, v.ForMe)
		}
	}
	if _, err = f.questions().Answer(f.ctx, f.owner, "answer", question.Answer{TaskID: id, QuestionID: q.ID, Body: "ok"}); err != nil {
		t.Fatal(err)
	}
	check(true)
	if err = f.comment(f.owner, "status", id); err != nil {
		t.Fatal(err)
	}
	check(true)
	if err = f.comment(f.agent, "progress", id); err != nil {
		t.Fatal(err)
	}
	check(false)
}

func TestReviewerWakesOnlyAfterBothReports(t *testing.T) {
	f := setup(t, nil)
	impl, review, retest := f.named(t, "implementation"), f.named(t, "review"), f.named(t, "retest")
	id := impl.Task.ID
	work := f.open(t, impl)
	s, err := f.results.Submit(f.ctx, f.agent, "submit", delivery.Submit{TaskID: id, ExecutionID: work.Execution.ID, Body: "candidate"})
	if err != nil {
		t.Fatal(err)
	}
	version := s.WaitVersion
	edit := taskcommand.WaitEdit{TaskID: id, ResultID: s.Result.CommitID, ExpectedVersion: &version, Tasks: []string{review.Task.ID, retest.Task.ID}}
	if err = f.tasks.Wait(f.ctx, f.owner, "review-wait", edit); err != nil {
		t.Fatal(err)
	}
	feed, _ := build.GetByID[changes.Feed](f.graph, "changes")
	page, err := feed.Changes(f.ctx, f.owner, "")
	if err != nil {
		t.Fatal(err)
	}
	for i, dep := range edit.Tasks {
		f.finishTask(t, dep)
		page, err = feed.Changes(f.ctx, f.owner, page.Cursor)
		if err != nil {
			t.Fatal(err)
		}
		ready := 0
		for _, x := range page.Changes {
			if x.TaskID == id && x.Action == "ready" {
				if x.Reason != "wait.released" {
					t.Fatal(x)
				}
				ready++
			}
		}
		v := f.read(t, id)
		if ready != i || (v.Wait == nil) != (i == 1) || (v.NextActor == taskview.ActorReviewer) != (i == 1) || v.Position.Status != flow.PhaseActive || v.Result.CommitID != edit.ResultID {
			t.Fatalf("after report %d: ready=%d, state=%+v", i+1, ready, v)
		}
	}
}
