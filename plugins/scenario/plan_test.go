package scenario_test

import (
	"errors"
	"testing"

	"github.com/lengzhao/pluginkit/build"
	"github.com/lengzhao/taskloom/cap/acceptance"
	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/catalog"
	"github.com/lengzhao/taskloom/cap/delivery"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/question"
	"github.com/lengzhao/taskloom/cap/record"
	"github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/cap/taskview"
)

func (f *fixture) named(t *testing.T, title string) taskview.View {
	t.Helper()
	d, e := f.tasks.Create(f.ctx, f.owner, "create-"+title, taskcommand.Create{ProjectID: "private", Title: title, Goal: "goal", Criteria: "criteria"})
	if e != nil {
		t.Fatal(e)
	}
	return d
}

func (f *fixture) finishTask(t *testing.T, id string) {
	t.Helper()
	if _, e := f.ex.Assign(f.ctx, f.owner, "assign-"+id, execution.Assignment{TaskID: id, Subject: "agent"}); e != nil {
		t.Fatal(e)
	}
	s, e := f.ex.Open(f.ctx, f.agent, "open-"+id, execution.Open{TaskID: id})
	if e != nil {
		t.Fatal(e)
	}
	s, e = f.results.Submit(f.ctx, f.agent, "submit-"+id, delivery.Submit{TaskID: id, ExecutionID: s.Execution.ID, Body: "done"})
	if e != nil {
		t.Fatal(e)
	}
	s, e = f.results.Review(f.ctx, f.owner, "review-"+id, acceptance.Decision{TaskID: id, Verdict: acceptance.Verdict{CommitID: s.Result.CommitID, Outcome: acceptance.OutcomeApproved}})
	if e != nil || s.Position.Status != "completed" {
		t.Fatal("task not completed", s.Position, e)
	}
}

// The parent cannot deliver until its subtasks are completed; a
// completed subtask only unblocks submission and never completes the parent.
func TestRequiredSubtaskGatesParentSubmission(t *testing.T) {
	f := setup(t, nil)
	parent := f.named(t, "parent")
	child, err := f.tasks.Create(f.ctx, f.owner, "child", taskcommand.Create{Title: "child", Goal: "g", ParentID: parent.Task.ID})
	if err != nil {
		t.Fatal(err)
	}

	s := f.read(t, parent.Task.ID)
	if len(s.Children) != 1 || s.Position.Waiting != "等待子任务结束" {
		t.Fatal("parent does not show its plan", s.Children, s.Position)
	}
	if v := f.read(t, child.Task.ID); v.Parent == nil || v.Parent.TaskID != parent.Task.ID {
		t.Fatal("child does not show its parent", v.Parent)
	}
	if _, e := f.ex.Assign(f.ctx, f.owner, "assign-parent", execution.Assignment{TaskID: parent.Task.ID, Subject: "agent"}); e != nil {
		t.Fatal(e)
	}
	s, e := f.ex.Open(f.ctx, f.agent, "open-parent", execution.Open{TaskID: parent.Task.ID})
	if e != nil {
		t.Fatal(e)
	}
	work := s.Execution.ID
	if v, _ := f.query.Read(f.ctx, f.agent, parent.Task.ID, taskview.TimelineFilter{}); v.CanSubmit || v.Blocked[taskview.ActionSubmit].Code != fault.CodeChildrenPending {
		t.Fatal("submit not blocked by the subtask", v.Blocked)
	}
	if _, e = f.results.Submit(f.ctx, f.agent, "early", delivery.Submit{TaskID: parent.Task.ID, ExecutionID: work, Body: "too early"}); !errors.Is(e, fault.ErrConflict) {
		t.Fatal("parent delivered before its required subtask", e)
	}
	if s = f.read(t, parent.Task.ID); s.Result != nil {
		t.Fatal("rejected submission left a result", s.Result)
	}

	events, _ := build.GetByID[record.EventLog](f.graph, "sql")
	before, _ := events.ReadEvents(f.ctx, "t", 0, 1000)
	f.finishTask(t, child.Task.ID)
	after, _ := events.ReadEvents(f.ctx, "t", 0, 1000)
	announced := false
	for _, ev := range after[len(before):] {
		announced = announced || ev.Resource == parent.Task.ID
	}
	if !announced {
		t.Fatal("parent not told its subtask changed")
	}
	if s = f.read(t, parent.Task.ID); s.Position.Status != "active" || s.Position.Waiting == "等待子任务结束" {
		t.Fatal("subtask completion must only unblock the parent", s.Position)
	}
	s, e = f.results.Submit(f.ctx, f.agent, "summary", delivery.Submit{TaskID: parent.Task.ID, ExecutionID: work, Body: "summary"})
	if e != nil || s.Position.State != "accepting" {
		t.Fatal("parent could not deliver once subtasks completed", s.Position, e)
	}
}

func TestHiddenSubtaskRevealsNothing(t *testing.T) {
	f := setup(t, nil)
	guest := f.human(t, "guest")
	parent := f.named(t, "parent")
	child, err := f.tasks.Create(f.ctx, f.owner, "child", taskcommand.Create{Title: "child", Goal: "g", ParentID: parent.Task.ID})
	if err != nil {
		t.Fatal(err)
	}
	if e := f.tasks.Commands.SetParticipant(f.ctx, f.owner, "join", taskcommand.Participation{TaskID: parent.Task.ID, Subject: "guest", Present: true}); e != nil {
		t.Fatal(e)
	}
	if _, err := f.controls.Cancel(f.ctx, f.owner, "cancel-hidden", flow.Cancel{Reason: "不再需要", TaskID: child.Task.ID}); err != nil {
		t.Fatal(err)
	}
	v, e := f.query.Read(f.ctx, guest, parent.Task.ID, taskview.TimelineFilter{})
	if e != nil {
		t.Fatal(e)
	}
	if len(v.Children) != 0 || !v.HiddenChildren || v.Position.WaitingOnSubtasks || v.NextActor != taskview.ActorOwner {
		t.Fatal("hidden subtask leaked or unannounced", v.Children, v.HiddenChildren)
	}
	if _, e = f.query.Read(f.ctx, guest, child.Task.ID, taskview.TimelineFilter{}); !errors.Is(e, az.ErrForbidden) {
		t.Fatal("relation granted access to the subtask", e)
	}
}

func TestBlockedParentLeavesInboxUntilSubtasksComplete(t *testing.T) {
	f := setup(t, nil)
	parent := f.named(t, "parent")
	child, err := f.tasks.Create(f.ctx, f.owner, "child", taskcommand.Create{Title: "child", Goal: "g", ParentID: parent.Task.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, e := f.ex.Assign(f.ctx, f.owner, "assign-parent", execution.Assignment{TaskID: parent.Task.ID, Subject: "agent"}); e != nil {
		t.Fatal(e)
	}
	s := f.read(t, parent.Task.ID)
	if !s.Position.WaitingOnSubtasks || s.NextActor != "" || s.Position.State != "executing" {
		t.Fatal("waiting on subtasks is not a blocked wait", s.Position, s.NextActor)
	}
	inbox := func(token string) map[string]pending {
		items, e := inbox(f.ctx, f.query, token, nil)
		if e != nil {
			t.Fatal(e)
		}
		out := map[string]pending{}
		for _, x := range items {
			out[x.TaskID] = x
		}
		return out
	}
	if x, ok := inbox(f.agent)[parent.Task.ID]; !ok || !x.WaitingOnSubtasks || x.NextActor != "" {
		t.Fatal("assignee does not see its blocked task as blocked", x, ok)
	}
	if x := inbox(f.owner)[parent.Task.ID]; !x.WaitingOnSubtasks {
		t.Fatal("owner does not see its blocked task as blocked", x)
	}
	// The owner is still asked to act on the subtask itself.
	if x := inbox(f.owner)[child.Task.ID]; x.WaitingOnSubtasks || x.NextActor != taskview.ActorOwner {
		t.Fatal("subtask action not routed to the owner", x)
	}
	// An open question is actionable even while blocked.
	if e := f.tasks.Commands.SetParticipant(f.ctx, f.owner, "join", taskcommand.Participation{TaskID: parent.Task.ID, Subject: "agent", Present: true}); e != nil {
		t.Fatal(e)
	}
	s, e := f.ex.Open(f.ctx, f.agent, "open-parent", execution.Open{TaskID: parent.Task.ID})
	if e != nil {
		t.Fatal(e)
	}
	q := f.questions()
	s, e = q.Ask(f.ctx, f.agent, "ask", question.Ask{TaskID: parent.Task.ID, Body: "which format?"})
	if e != nil || s.NextActor != taskview.ActorAddressee {
		t.Fatal("question hidden by the block", s.NextActor, e)
	}
	if _, e = q.Answer(f.ctx, f.owner, "answer", question.Answer{TaskID: parent.Task.ID, QuestionID: s.Questions[0].ID, Body: "markdown"}); e != nil {
		t.Fatal(e)
	}
	f.finishTask(t, child.Task.ID)
	s = f.read(t, parent.Task.ID)
	if s.Position.WaitingOnSubtasks || s.NextActor != taskview.ActorAssignee {
		t.Fatal("parent not unblocked", s.Position, s.NextActor)
	}
	if x, ok := inbox(f.agent)[parent.Task.ID]; !ok || x.WaitingOnSubtasks || x.NextActor != taskview.ActorAssignee {
		t.Fatal("assignee not asked to deliver the parent", x, ok)
	}
}

// Creating under a parent is one command: the task, its link and the parent's
// timeline event commit together, or nothing does.
func TestCreateUnderParentIsAtomic(t *testing.T) {
	f := setup(t, nil)
	parent := f.named(t, "parent")
	in := taskcommand.Create{Title: "child", Goal: "goal", Criteria: "criteria", ParentID: parent.Task.ID}
	ref, e := f.tasks.Commands.Create(f.ctx, f.owner, "create-child", in)
	if e != nil {
		t.Fatal(e)
	}
	again, e := f.tasks.Commands.Create(f.ctx, f.owner, "create-child", in)
	if e != nil || again.TaskID != ref.TaskID {
		t.Fatal("replay created another subtask", again, e)
	}
	s := f.read(t, parent.Task.ID)
	if len(s.Children) != 1 || s.Children[0].TaskID != ref.TaskID || !s.Position.WaitingOnSubtasks {
		t.Fatal("subtask not placed with its creation", s.Children, s.Position)
	}

	// A frozen parent rejects the placement, and the task is not created either.
	if _, e = f.controls.Cancel(f.ctx, f.owner, "cancel", flow.Cancel{Reason: "不再需要", TaskID: parent.Task.ID}); e != nil {
		t.Fatal(e)
	}
	before, _, _ := f.query.List(f.ctx, f.owner, taskview.ListFilter{})
	in.Title = "late"
	if _, e = f.tasks.Commands.Create(f.ctx, f.owner, "create-late", in); !errors.Is(e, fault.ErrConflict) {
		t.Fatal("subtask created under a cancelled parent", e)
	}
	if after, _, _ := f.query.List(f.ctx, f.owner, taskview.ListFilter{}); len(after) != len(before) {
		t.Fatal("failed placement left a task behind", len(before), len(after))
	}
	if _, e = f.tasks.Commands.Create(f.ctx, f.agent, "agent-create", taskcommand.Create{Title: "x", Goal: "g", ParentID: parent.Task.ID}); e == nil {
		t.Fatal("agent created a subtask")
	}
}

// A subtask shares its parent's project unless it names another, even when
// its creator could not file there itself; naming another project needs
// filing rights there.
func TestSubtaskProject(t *testing.T) {
	f := setup(t, nil)
	cat, ok := build.GetByID[catalog.Service](f.graph, "catalog")
	if !ok {
		t.Fatal("catalog not built")
	}
	project, e := cat.SaveProject(f.ctx, f.owner, "project", catalog.ProjectEdit{Name: "p", Owner: "owner"})
	if e != nil {
		t.Fatal(e)
	}
	other, e := cat.SaveProject(f.ctx, f.owner, "other", catalog.ProjectEdit{Name: "o", Owner: "owner"})
	if e != nil {
		t.Fatal(e)
	}
	d, e := f.tasks.Create(f.ctx, f.owner, "parent", taskcommand.Create{Title: "parent", Goal: "goal", Criteria: "criteria", ProjectID: project})
	if e != nil {
		t.Fatal(e)
	}
	f.open(t, d)
	parent := d.Task.ID
	projectOf := func(id string) string {
		t.Helper()
		v, e := f.query.Read(f.ctx, f.owner, id, taskview.TimelineFilter{})
		if e != nil {
			t.Fatal(e)
		}
		return v.Task.ProjectID
	}
	// The Agent is no project member, yet its split stays in the parent's project.
	ref, e := f.tasks.Commands.Create(f.ctx, f.agent, "agent-part", taskcommand.Create{Title: "part", Goal: "g", ParentID: parent})
	if e != nil {
		t.Fatal(e)
	}
	if got := projectOf(ref.TaskID); got != project {
		t.Fatalf("agent subtask project = %q, want %q", got, project)
	}
	// Naming the parent's own project is the same request.
	ref, e = f.tasks.Commands.Create(f.ctx, f.owner, "same", taskcommand.Create{Title: "part", Goal: "g", ParentID: parent, ProjectID: project})
	if e != nil {
		t.Fatal(e)
	}
	if got := projectOf(ref.TaskID); got != project {
		t.Fatalf("subtask project = %q, want %q", got, project)
	}
	ref, e = f.tasks.Commands.Create(f.ctx, f.owner, "elsewhere", taskcommand.Create{Title: "part", Goal: "g", ParentID: parent, ProjectID: other})
	if e != nil {
		t.Fatal("subtask could not name another project", e)
	}
	if got := projectOf(ref.TaskID); got != other {
		t.Fatalf("subtask project = %q, want %q", got, other)
	}
	// The Agent belongs to neither project, so it cannot file a split elsewhere.
	if _, e = f.tasks.Commands.Create(f.ctx, f.agent, "agent-elsewhere", taskcommand.Create{Title: "part", Goal: "g", ParentID: parent, ProjectID: other}); !errors.Is(e, az.ErrForbidden) {
		t.Fatal("agent filed a subtask into a project it is not in", e)
	}
	// Archiving closes a project to new top-level tasks, not to splitting work already in it.
	if _, e = cat.SaveProject(f.ctx, f.owner, "archive", catalog.ProjectEdit{ID: project, Name: "p", Owner: "owner", Archived: true, ExpectedVersion: 1}); e != nil {
		t.Fatal(e)
	}
	ref, e = f.tasks.Commands.Create(f.ctx, f.owner, "archived", taskcommand.Create{Title: "part", Goal: "g", ParentID: parent})
	if e != nil {
		t.Fatal("subtask of a task in an archived project refused", e)
	}
	if got := projectOf(ref.TaskID); got != project {
		t.Fatalf("archived parent's subtask project = %q, want %q", got, project)
	}
}

func assertSplit(t *testing.T, f *fixture, token, id string, want bool) {
	t.Helper()
	v, err := f.query.Read(f.ctx, token, id, taskview.TimelineFilter{})
	if err != nil || v.CanSplit != want {
		t.Fatalf("detail CanSplit=%v want %v: %v", v.CanSplit, want, err)
	}
	rows, _, err := f.query.List(f.ctx, token, taskview.ListFilter{IDs: []string{id}})
	if err != nil || len(rows) != 1 || rows[0].CanSplit != want {
		t.Fatalf("list CanSplit want %v: %+v %v", want, rows, err)
	}
}

func TestSplitAfterRejectionAndCancelUnblocks(t *testing.T) {
	f := setup(t, nil)
	d := f.create(t)
	id := d.Task.ID
	assertSplit(t, f, f.owner, id, true)
	work := f.open(t, d).Execution.ID
	assertSplit(t, f, f.agent, id, true)
	in := delivery.Submit{TaskID: id, ExecutionID: work, Body: "result"}
	r, err := f.results.Submit(f.ctx, f.agent, "submit", in)
	if err != nil {
		t.Fatal(err)
	}
	child := taskcommand.Create{Title: "part", Goal: "g", ParentID: id}
	if _, err = f.tasks.Create(f.ctx, f.owner, "pending", child); !errors.Is(err, fault.ErrConflict) {
		t.Fatal("split pending", err)
	}
	decision := acceptance.Decision{TaskID: id, Verdict: acceptance.Verdict{CommitID: r.Result.CommitID, Outcome: acceptance.OutcomeRejected, Reason: "split"}}
	if _, err = f.results.Review(f.ctx, f.owner, "reject", decision); err != nil {
		t.Fatal(err)
	}
	assertSplit(t, f, f.owner, id, true)
	assertSplit(t, f, f.agent, id, true)
	c, err := f.tasks.Create(f.ctx, f.owner, "split", child)
	if err != nil {
		t.Fatal(err)
	}
	if !f.read(t, id).Position.WaitingOnSubtasks {
		t.Fatal("rejected parent not waiting for child")
	}
	decision.Outcome = acceptance.OutcomeApproved
	if _, err = f.results.Review(f.ctx, f.owner, "stale", decision); !errors.Is(err, fault.ErrConflict) {
		t.Fatal("stale approval", err)
	}
	if _, err = f.results.Submit(f.ctx, f.agent, "early", in); !errors.Is(err, fault.ErrConflict) {
		t.Fatal("early", err)
	}
	if _, err = f.controls.Cancel(f.ctx, f.owner, "cancel", flow.Cancel{Reason: "不再需要", TaskID: c.Task.ID}); err != nil {
		t.Fatal(err)
	}
	assertSplit(t, f, f.owner, c.Task.ID, false)
	next, err := f.results.Submit(f.ctx, f.agent, "retry", in)
	if err != nil || next.Result == nil || next.Result.CommitID == decision.CommitID {
		t.Fatal("resubmit", err)
	}
}

func TestSplitAndSubmitSerialize(t *testing.T) {
	f := setup(t, nil)
	d := f.create(t)
	work := f.open(t, d).Execution.ID
	start := make(chan struct{})
	errs := make(chan error, 2)
	go func() {
		<-start
		_, err := f.tasks.Commands.Create(f.ctx, f.owner, "split", taskcommand.Create{Title: "part", Goal: "g", ParentID: d.Task.ID})
		errs <- err
	}()
	go func() {
		<-start
		_, err := f.results.Submit(f.ctx, f.agent, "submit", delivery.Submit{TaskID: d.Task.ID, ExecutionID: work, Body: "result"})
		errs <- err
	}()
	close(start)
	a, b := <-errs, <-errs
	if a == nil {
		a, b = b, a
	}
	if b != nil || !errors.Is(a, fault.ErrConflict) {
		t.Fatal(a, b)
	}
	v := f.read(t, d.Task.ID)
	if (v.Result != nil) == v.Position.WaitingOnSubtasks {
		t.Fatal(v)
	}
}
