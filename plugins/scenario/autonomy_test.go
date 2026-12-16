package scenario_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/delivery"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/runtime/config"
)

// setupErr only builds the graph with the override, reporting its error.
func setupErr(t *testing.T, override map[string]any) (any, error) {
	t.Helper()
	dir := t.TempDir()
	override["sql"] = map[string]any{"config": map[string]any{"dsn": filepath.Join(dir, "db")}}
	b, _ := json.Marshal(override)
	overlay := filepath.Join(dir, "config.yaml")
	if e := os.WriteFile(overlay, b, 0600); e != nil {
		t.Fatal(e)
	}
	_, graph, e := config.BuildFiles(context.Background(), "../../base.yaml", overlay)
	return graph, e
}

// splitting returns a parent task the Agent is executing.
func splitting(t *testing.T, f *fixture) string {
	t.Helper()
	parent := f.create(t)
	f.open(t, parent)
	return parent.Task.ID
}

// C23: an Agent pushes its own split forward. Its subtasks complete on a
// valid result unless it asks for review, and it may assign them, itself
// included, in the same command.
func TestAgentSplitAcceptanceAndAssignment(t *testing.T) {
	f := setup(t, nil)
	lead := f.human(t, "lead")
	parent := splitting(t, f)
	create := func(key string, in taskcommand.Create) (string, error) {
		in.ParentID = parent
		if in.Title == "" {
			in.Title = "part"
		}
		if in.Goal == "" {
			in.Goal = "g"
		}
		ref, e := f.tasks.Commands.Create(f.ctx, f.agent, key, in)
		return ref.TaskID, e
	}

	// Default: no review, assigned to itself, claimed and delivered.
	mine, e := create("mine", taskcommand.Create{Goal: "g", Criteria: "c", Assignee: "agent"})
	if e != nil {
		t.Fatal(e)
	}
	s := f.read(t, mine)
	if s.Position.Acceptance != flow.AcceptanceNone || s.Assignee != "agent" {
		t.Fatal("Agent subtask: none by default, assigned to itself", s.Position.Acceptance, s.Assignee)
	}
	s, e = f.ex.Open(f.ctx, f.agent, "open-mine", execution.Open{TaskID: mine})
	if e != nil {
		t.Fatal("self-assigned subtask could not be claimed", e)
	}
	if s, e = f.results.Submit(f.ctx, f.agent, "submit-mine", delivery.Submit{TaskID: mine, ExecutionID: s.Execution.ID, Body: "done"}); e != nil || s.Position.Status != flow.PhaseCompleted {
		t.Fatal("none subtask did not complete on its result", s.Position.Status, e)
	}

	// Asked-for review, handed to a person who starts at once.
	theirs, e := create("theirs", taskcommand.Create{Goal: "g", Criteria: "c", Acceptance: flow.AcceptanceManual, Assignee: "lead"})
	if e != nil {
		t.Fatal(e)
	}
	s, e = f.snap(lead, theirs)
	if e != nil || s.Position.Acceptance != flow.AcceptanceManual || s.Assignee != "lead" || s.Execution == nil || !s.Execution.Writable {
		t.Fatal("manual subtask assigned to a person", s.Position.Acceptance, s.Assignee, s.Execution, e)
	}

	// Failures leave no task behind.
	before := len(f.read(t, parent).Children)
	// Criteria are optional; the goal is required at creation.
	if _, e = f.tasks.Commands.Create(f.ctx, f.agent, "incomplete", taskcommand.Create{Title: "part", ParentID: parent, Criteria: "c", Assignee: "agent"}); !errors.Is(e, fault.ErrInput) {
		t.Fatal("created a subtask without a goal", e)
	}
	if _, e = create("bogus", taskcommand.Create{Goal: "g", Criteria: "c", Acceptance: "later"}); !errors.Is(e, fault.ErrInput) {
		t.Fatal("unknown acceptance mode accepted", e)
	}
	if after := len(f.read(t, parent).Children); after != before {
		t.Fatal("a failed creation left a subtask", before, after)
	}
}

// The deployment limits whom an Agent may assign: self, or nobody.
func TestAgentAssignPolicy(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		policy      string
		self, other bool
	}{{"self", true, false}, {"none", false, false}} {
		f := newFixture(t, map[string]any{"task-commands": map[string]any{"config": map[string]any{"agentAssign": c.policy}}})
		f.human(t, "lead")
		parent := splitting(t, f)
		for _, who := range []struct {
			subject string
			allowed bool
		}{{"agent", c.self}, {"lead", c.other}} {
			_, e := f.tasks.Commands.Create(f.ctx, f.agent, c.policy+who.subject, taskcommand.Create{Title: "part", Goal: "g", Criteria: "c", ParentID: parent, Assignee: who.subject})
			if who.allowed && e != nil || !who.allowed && !errors.Is(e, az.ErrForbidden) {
				t.Fatal(c.policy, who.subject, e)
			}
		}
		if _, e := f.tasks.Commands.Create(f.ctx, f.agent, c.policy+"unassigned", taskcommand.Create{Title: "part", Goal: "g", ParentID: parent}); e != nil {
			t.Fatal("policy blocked an unassigned subtask", c.policy, e)
		}
	}
	if _, e := setupErr(t, map[string]any{"task-commands": map[string]any{"config": map[string]any{"agentAssign": "anyone"}}}); e == nil {
		t.Fatal("unknown agentAssign built")
	}
}

// A person may also create, choose acceptance and assign in one command, with
// the same rights the assign command needs.
func TestPersonCreatesAndAssigns(t *testing.T) {
	f := setup(t, nil)
	lead := f.human(t, "lead")
	leadProject := f.testProject(t, f.owner, "leadProject", "lead")
	d, e := f.tasks.Create(f.ctx, lead, "mine", taskcommand.Create{ProjectID: leadProject, Title: "t", Goal: "g", Criteria: "c", Acceptance: flow.AcceptanceNone, Assignee: "agent"})
	if e != nil {
		t.Fatal(e)
	}
	if s := f.read(t, d.Task.ID); s.Position.Acceptance != flow.AcceptanceNone || s.Assignee != "agent" {
		t.Fatal("person's acceptance or assignment not applied", s.Position.Acceptance, s.Assignee)
	}
	if s := f.read(t, f.create(t).Task.ID); s.Position.Acceptance != flow.AcceptanceManual {
		t.Fatal("person's task lost the deployment default", s.Position.Acceptance)
	}
	// Owning the parent's plan is not owning the new subtask: naming another
	// owner leaves a non-admin creator without assignment rights.
	f.human(t, "third")
	if _, e = f.tasks.Commands.Create(f.ctx, lead, "for-third", taskcommand.Create{Title: "t", Goal: "g", Criteria: "c", ParentID: d.Task.ID, Owner: "third", Assignee: "agent"}); !errors.Is(e, az.ErrForbidden) {
		t.Fatal("non-owner assigned a new task", e)
	}
}
