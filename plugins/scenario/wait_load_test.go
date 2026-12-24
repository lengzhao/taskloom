package scenario_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/lengzhao/pluginkit/build"
	"github.com/lengzhao/taskloom/cap/delivery"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/task"
	"github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/cap/taskwait"
)

// Use the real terminal command. Roll back the outer transaction to reuse the
// same graph and verify that releases and command receipts are atomic.
func fanIn(t testing.TB, n, width int) func() {
	f := newFixture(t, nil)
	d, err := f.tasks.Create(f.ctx, f.owner, "create", taskcommand.Create{ProjectID: "private", Title: "target", Goal: "goal"})
	if err != nil {
		t.Fatal(err)
	}
	id := d.Task.ID
	s, err := f.ex.Assign(f.ctx, f.owner, "self", execution.Assignment{TaskID: id, Subject: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	waits, _ := build.GetByID[taskwait.Store](f.graph, "sql")
	pos, _ := build.GetByID[flow.PositionStore](f.graph, "sql")
	err = f.tx.Do(f.ctx, func(tx context.Context) error {
		ids := []string{id}
		for i := 1; i < width; i++ {
			dep := fmt.Sprintf("dep%d", i)
			if err := pos.CreatePosition(tx, flow.Position{Tenant: "t", TaskID: dep, Status: flow.PhaseCompleted}); err != nil {
				return err
			}
			ids = append(ids, dep)
		}
		for i := range n {
			if err := waits.ReplaceWait(tx, "t", fmt.Sprint(i), taskwait.Wait{Tasks: ids}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	rollback := errors.New("reset fixture")
	return func() {
		err := f.tx.Do(f.ctx, func(tx context.Context) error {
			if _, err := f.results.c.Submit(tx, f.owner, "submit", delivery.Submit{TaskID: id, ExecutionID: s.Execution.ID, Body: "done"}); err != nil {
				return err
			}
			remaining, err := waits.Dependents(tx, "t", id)
			if err != nil || len(remaining) != 0 {
				return fmt.Errorf("remaining %d: %v", len(remaining), err)
			}
			return rollback
		})
		if !errors.Is(err, rollback) {
			t.Fatal(err)
		}
		remaining, err := waits.Dependents(f.ctx, "t", id)
		if err != nil || len(remaining) != n {
			t.Fatal("rollback", len(remaining), err)
		}
	}
}

func TestWaitFanInRollback(t *testing.T) {
	run := fanIn(t, 205, 3)
	run()
	run()
}

func BenchmarkWaitMaxDependencies(b *testing.B) {
	run := fanIn(b, 1000, 100)
	b.ResetTimer()
	for range b.N {
		run()
	}
}

func BenchmarkWaitFanIn(b *testing.B) {
	for _, n := range []int{10, 100, 1000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			run := fanIn(b, n, 20)
			b.ResetTimer()
			for range b.N {
				run()
			}
		})
	}
}

// Only the direct target is user-visible. Descendants include both immutable
// tree edges and explicit waits, including a possible back edge to the editor.
func waitGraph(t testing.TB, width, depth int, cycle bool) func() error {
	f := newFixture(t, nil)
	create := func(name string) string {
		v, err := f.tasks.Create(f.ctx, f.owner, name, taskcommand.Create{ProjectID: "private", Title: name, Goal: "goal"})
		if err != nil {
			t.Fatal(err)
		}
		return v.Task.ID
	}
	source, root := create("source"), create("root")
	if _, err := f.ex.Assign(f.ctx, f.owner, "self", execution.Assignment{TaskID: source, Subject: "owner"}); err != nil {
		t.Fatal(err)
	}
	waits, _ := build.GetByID[taskwait.Store](f.graph, "sql")
	pos, _ := build.GetByID[flow.PositionStore](f.graph, "sql")
	tasks, _ := build.GetByID[task.Store](f.graph, "sql")
	if err := f.tx.Do(f.ctx, func(tx context.Context) error {
		var last string
		for i := range width {
			parent := root
			for j := range depth {
				last = fmt.Sprintf("child%d-%d", i, j)
				if err := tasks.CreateTask(tx, task.Task{Tenant: "t", ID: last, ParentID: parent, Owner: "owner"}); err != nil {
					return err
				}
				if err := pos.CreatePosition(tx, flow.Position{Tenant: "t", TaskID: last, Status: flow.PhaseActive}); err != nil {
					return err
				}
				parent = last
			}
		}
		if cycle {
			return waits.ReplaceWait(tx, "t", last, taskwait.Wait{Tasks: []string{source}})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rollback := errors.New("reset graph")
	return func() error {
		var zero int64
		err := f.tx.Do(f.ctx, func(tx context.Context) error {
			if err := f.tasks.Wait(tx, f.owner, "wait", taskcommand.WaitEdit{TaskID: source, ExpectedVersion: &zero, Tasks: []string{root}}); err != nil {
				return err
			}
			return rollback
		})
		if errors.Is(err, rollback) {
			return nil
		}
		return err
	}
}

func TestWaitMixedCycle(t *testing.T) {
	for _, size := range [][2]int{{405, 1}, {1, 120}} {
		if err := waitGraph(t, size[0], size[1], true)(); !errors.Is(err, fault.ErrConflict) {
			t.Fatal(size, err)
		}
		if err := waitGraph(t, size[0], size[1], false)(); err != nil {
			t.Fatal(size, err)
		}
	}
}

func BenchmarkWaitGraph(b *testing.B) {
	for _, size := range [][2]int{{1000, 1}, {1, 100}} {
		b.Run(fmt.Sprintf("%dx%d", size[0], size[1]), func(b *testing.B) {
			run := waitGraph(b, size[0], size[1], false)
			b.ResetTimer()
			for range b.N {
				if err := run(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// A full page of blocked sources must not prevent later pages from releasing.
// A second tenant may use the same IDs without sharing any dependency edges.
func TestWaitReleaseSkipsBlockedPage(t *testing.T) {
	f := setup(t, nil)
	target, other := f.named(t, "target").Task.ID, f.named(t, "other").Task.ID
	waits, _ := build.GetByID[taskwait.Store](f.graph, "sql")
	if err := f.tx.Do(f.ctx, func(tx context.Context) error {
		for i := range 405 {
			ids := []string{target}
			if i < 200 || i >= 400 {
				ids = append(ids, other)
			}
			if err := waits.ReplaceWait(tx, "t", fmt.Sprintf("source-%03d", i), taskwait.Wait{Tasks: ids}); err != nil {
				return err
			}
		}
		return waits.ReplaceWait(tx, "other", "source-250", taskwait.Wait{Tasks: []string{target}})
	}); err != nil {
		t.Fatal(err)
	}
	check := func(tenant, id string, active bool) {
		t.Helper()
		state, err := waits.WaitState(f.ctx, tenant, id)
		want := int64(2)
		if active {
			want = 1
		}
		if err != nil || (state.Wait != nil) != active || state.WaitVersion != want {
			t.Fatal(tenant, id, state, err)
		}
	}
	f.finishTask(t, target)
	check("t", "source-000", true)
	check("t", "source-250", false)
	check("t", "source-404", true)
	check("other", "source-250", true)
	if _, err := f.controls.Cancel(f.ctx, f.owner, "cancel-other", flow.Cancel{Reason: "不再需要", TaskID: other}); err != nil {
		t.Fatal(err)
	}
	check("t", "source-000", false)
	check("t", "source-404", false)
	check("other", "source-250", true)
}
