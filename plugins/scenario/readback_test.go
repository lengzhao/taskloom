package scenario_test

import (
	"context"

	"github.com/lengzhao/pluginkit/build"

	"github.com/lengzhao/taskloom/cap/acceptance"
	"github.com/lengzhao/taskloom/cap/delivery"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/question"
	"github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/cap/taskview"
)

// Commands return only a Ref; the API answers with the caller's current
// snapshot. These adapters do the same, so tests assert on read-back facts.
type readBack struct{ q taskview.Queries }

func (r readBack) after(ctx context.Context, token string, ref flow.Ref, e error) (taskview.Snapshot, error) {
	if e != nil {
		return taskview.Snapshot{}, e
	}
	v, e := r.q.Read(ctx, token, ref.TaskID, taskview.TimelineFilter{})
	return v.Snapshot, e
}

// pending is one inbox row as the tests assert on it.
type pending struct {
	TaskID, Title     string
	NextActor         taskview.Actor
	WaitingOnSubtasks bool
}

// inbox lists the caller's work (List with Mine).
func inbox(ctx context.Context, q taskview.Queries, token string, ids []string) ([]pending, error) {
	rows, _, e := q.List(ctx, token, taskview.ListFilter{IDs: ids, Mine: true})
	out := []pending{}
	for _, r := range rows {
		x := pending{TaskID: r.Task.ID, Title: r.Task.Title, WaitingOnSubtasks: !r.ForMe}
		if r.ForMe {
			x.NextActor = r.NextActor
		}
		out = append(out, x)
	}
	return out, e
}

type executionCommands struct {
	c execution.Commands
	readBack
}

func (x executionCommands) Assign(ctx context.Context, token, key string, in execution.Assignment) (taskview.Snapshot, error) {
	ref, e := x.c.Assign(ctx, token, key, in)
	return x.after(ctx, token, ref, e)
}
func (x executionCommands) Open(ctx context.Context, token, key string, in execution.Open) (taskview.Snapshot, error) {
	ref, e := x.c.Open(ctx, token, key, in)
	return x.after(ctx, token, ref, e)
}

type resultCommands struct {
	c resultsAPI
	readBack
}

func (x resultCommands) Submit(ctx context.Context, token, key string, in delivery.Submit) (taskview.Snapshot, error) {
	ref, e := x.c.Submit(ctx, token, key, in)
	return x.after(ctx, token, ref, e)
}
func (x resultCommands) Review(ctx context.Context, token, key string, in acceptance.Decision) (taskview.Snapshot, error) {
	ref, e := x.c.Review(ctx, token, key, in)
	return x.after(ctx, token, ref, e)
}

type controlCommands struct {
	c flow.Commands
	readBack
}

func (x controlCommands) Cancel(ctx context.Context, token, key string, in flow.Cancel) (taskview.Snapshot, error) {
	ref, e := x.c.Cancel(ctx, token, key, in)
	return x.after(ctx, token, ref, e)
}
func (x controlCommands) Restart(ctx context.Context, token, key string, in flow.Restart) (taskview.Snapshot, error) {
	ref, e := x.c.Restart(ctx, token, key, in)
	return x.after(ctx, token, ref, e)
}

type questionCommands struct {
	c question.Commands
	readBack
}

func (x questionCommands) Ask(ctx context.Context, token, key string, in question.Ask) (taskview.Snapshot, error) {
	ref, e := x.c.Ask(ctx, token, key, in)
	return x.after(ctx, token, ref, e)
}
func (x questionCommands) Answer(ctx context.Context, token, key string, in question.Answer) (taskview.Snapshot, error) {
	ref, e := x.c.Answer(ctx, token, key, in)
	return x.after(ctx, token, ref, e)
}
func (x questionCommands) Close(ctx context.Context, token, key string, in question.Close) (taskview.Snapshot, error) {
	ref, e := x.c.Close(ctx, token, key, in)
	return x.after(ctx, token, ref, e)
}

func (f *fixture) questions() questionCommands {
	c, _ := build.GetByID[question.Commands](f.graph, "question-commands")
	return questionCommands{c, readBack{f.query}}
}

// taskCommands reads task views back after task commands.
type taskCommands struct {
	taskcommand.Commands
	q taskview.Queries
}

func (x taskCommands) Create(ctx context.Context, token, key string, in taskcommand.Create) (taskview.View, error) {
	ref, e := x.Commands.Create(ctx, token, key, in)
	if e != nil {
		return taskview.View{}, e
	}
	return x.q.Read(ctx, token, ref.TaskID, taskview.TimelineFilter{})
}
func (x taskCommands) Rename(ctx context.Context, token, key string, in taskcommand.Rename) (taskview.View, error) {
	ref, e := x.Commands.Rename(ctx, token, key, in)
	if e != nil {
		return taskview.View{}, e
	}
	return x.q.Read(ctx, token, ref.TaskID, taskview.TimelineFilter{})
}
func (x taskCommands) Edit(ctx context.Context, token, key string, in taskcommand.Edit) (taskview.View, error) {
	ref, e := x.Commands.Edit(ctx, token, key, in)
	if e != nil {
		return taskview.View{}, e
	}
	return x.q.Read(ctx, token, ref.TaskID, taskview.TimelineFilter{})
}

// snap reads the caller's snapshot of a task.
func (f *fixture) snap(token, id string) (taskview.Snapshot, error) {
	v, e := f.query.Read(f.ctx, token, id, taskview.TimelineFilter{})
	return v.Snapshot, e
}
