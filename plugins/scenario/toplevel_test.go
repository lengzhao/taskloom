package scenario_test

import (
	"errors"
	"testing"

	"github.com/lengzhao/taskloom/cap/taskview"

	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/catalog"
	"github.com/lengzhao/taskloom/cap/delivery"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/taskcommand"
)

// C25: an Agent creates a top-level task through the same command as a
// subtask, without ParentID. Its owner answers for it unless Owner names
// another person; the Agent follows it as a participant.
func TestAgentCreatesTopLevelTask(t *testing.T) {
	f := setup(t, nil)
	lead := f.human(t, "lead")
	create := func(key string, in taskcommand.Create) (string, error) {
		if in.Title == "" {
			in.Title = "top"
		}
		if in.Goal == "" {
			in.Goal = "g"
		}
		ref, e := f.tasks.Commands.Create(f.ctx, f.agent, key, in)
		return ref.TaskID, e
	}

	id, e := create("mine", taskcommand.Create{ProjectID: "shared", Goal: "g", Assignee: "agent"})
	if e != nil {
		t.Fatal(e)
	}
	s := f.read(t, id)
	v, _ := f.query.Read(f.ctx, f.owner, id, taskview.TimelineFilter{})
	if v.Task.Owner != "owner" || s.Position.Acceptance != flow.AcceptanceNone || s.Assignee != "agent" {
		t.Fatal("owned by the Agent's owner, no review by default, assigned", v.Task.Owner, s.Position.Acceptance, s.Assignee)
	}
	if !f.visible(f.agent, id) {
		t.Fatal("the creating Agent cannot follow its task")
	}
	// It works the task like any other: claim and deliver.
	s, e = f.ex.Open(f.ctx, f.agent, "open-mine", execution.Open{TaskID: id})
	if e != nil {
		t.Fatal(e)
	}
	if s, e = f.results.Submit(f.ctx, f.agent, "submit-mine", delivery.Submit{TaskID: id, ExecutionID: s.Execution.ID, Body: "done"}); e != nil || s.Position.Status != flow.PhaseCompleted {
		t.Fatal("top-level none task did not complete", s.Position.Status, e)
	}

	// Owner names another person; review may be asked for.
	id, e = create("for-lead", taskcommand.Create{ProjectID: "shared", Owner: "lead", Acceptance: flow.AcceptanceManual})
	if e != nil {
		t.Fatal(e)
	}
	if v, e := f.query.Read(f.ctx, lead, id, taskview.TimelineFilter{}); e != nil || v.Task.Owner != "lead" || v.Position.Acceptance != flow.AcceptanceManual {
		t.Fatal("named owner", v.Task.Owner, e)
	}

	// Owners are people; Required needs a parent.
	for _, owner := range []string{"agent", "nobody"} {
		if _, e = create("owner-"+owner, taskcommand.Create{ProjectID: "shared", Owner: owner}); !errors.Is(e, fault.ErrInput) {
			t.Fatal("owner must be an active person", owner, e)
		}
	}

	// Filing under a project still needs the Agent to belong to it.
	c := f.catalog(t)
	project, e := c.SaveProject(f.ctx, lead, "project", catalog.ProjectEdit{Name: "p", Owner: "lead"})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = create("outsider", taskcommand.Create{ProjectID: project}); !errors.Is(e, az.ErrForbidden) {
		t.Fatal("Agent filed into a project it does not belong to", e)
	}
	if _, e = c.SaveProject(f.ctx, lead, "project-2", catalog.ProjectEdit{ID: project, Name: "p", Owner: "lead", Members: []string{"agent"}, ExpectedVersion: 1}); e != nil {
		t.Fatal(e)
	}
	if _, e = create("member", taskcommand.Create{ProjectID: project}); e != nil {
		t.Fatal("project member Agent could not file", e)
	}

	// The deployment's assignment policy applies at the top level too.
	g := newFixture(t, map[string]any{"task-commands": map[string]any{"config": map[string]any{"agentAssign": "none"}}})
	if _, e = g.tasks.Commands.Create(g.ctx, g.agent, "policy", taskcommand.Create{ProjectID: "shared", Title: "t", Goal: "g", Assignee: "agent"}); !errors.Is(e, az.ErrForbidden) {
		t.Fatal("assignment policy ignored at the top level", e)
	}

	// With its owner gone, the Agent must name one.
	if e = f.security.Create(f.ctx, f.owner, "create-helper", identity.Principal{Tenant: "t", ID: "helper", Kind: "agent", OwnerID: "lead"}); e != nil {
		t.Fatal(e)
	}
	helper := f.credential(t, "helper", "issue-helper")
	f.human(t, "third")
	if e = f.deactivate(t, "lead"); e != nil {
		t.Fatal(e)
	}
	helperProject := f.testProject(t, f.owner, "helperProject", "helper")
	if _, e = f.tasks.Commands.Create(f.ctx, helper, "orphan", taskcommand.Create{ProjectID: helperProject, Title: "t", Goal: "g"}); !errors.Is(e, fault.ErrInput) {
		t.Fatal("task created for an inactive owner", e)
	}
	if _, e = f.tasks.Commands.Create(f.ctx, helper, "orphan-named", taskcommand.Create{ProjectID: helperProject, Title: "t", Goal: "g", Owner: "third"}); e != nil {
		t.Fatal(e)
	}
}

// A person may also name another owner at the top level; the creator then
// follows the task and assigns it only as an administrator.
func TestPersonNamesTopLevelOwner(t *testing.T) {
	f := setup(t, nil)
	lead := f.human(t, "lead")
	f.human(t, "third")
	leadProject := f.testProject(t, f.owner, "leadProject", "lead")
	ref, e := f.tasks.Commands.Create(f.ctx, lead, "for-third", taskcommand.Create{ProjectID: leadProject, Title: "t", Goal: "g", Owner: "third"})
	if e != nil {
		t.Fatal(e)
	}
	v, e := f.query.Read(f.ctx, lead, ref.TaskID, taskview.TimelineFilter{})
	if e != nil || v.Task.Owner != "third" {
		t.Fatal("named owner, creator still reads", v.Task.Owner, e)
	}
	if _, e = f.tasks.Commands.Create(f.ctx, lead, "assign-third", taskcommand.Create{ProjectID: leadProject, Title: "t", Goal: "g", Owner: "third", Assignee: "agent"}); !errors.Is(e, az.ErrForbidden) {
		t.Fatal("non-owner assigned a new task", e)
	}
	if _, e = f.tasks.Commands.Create(f.ctx, f.owner, "admin-assign", taskcommand.Create{ProjectID: "shared", Title: "t", Goal: "g", Owner: "third", Assignee: "agent"}); e != nil {
		t.Fatal("administrator could not assign", e)
	}
}

func TestAgentCreatesProjectForActiveOwnerOnly(t *testing.T) {
	f := setup(t, nil)
	f.human(t, "lead")
	if err := f.security.Create(f.ctx, f.owner, "create-helper", identity.Principal{Tenant: "t", ID: "helper", Kind: "agent", OwnerID: "lead"}); err != nil {
		t.Fatal(err)
	}
	token := f.credential(t, "helper", "issue-helper")
	c := f.catalog(t)
	in := catalog.ProjectEdit{Name: "Agent project", Description: "integration"}
	create := func() (string, error) { return c.SaveProject(f.ctx, token, "new", in) }
	id, err := create()
	if err != nil {
		t.Fatal(err)
	}
	p, err := c.Project(f.ctx, token, id)
	if err != nil || p.Owner != "lead" || len(p.Members) != 1 || p.Members[0] != "helper" || p.Description != in.Description {
		t.Fatal(p, err)
	}
	if again, err := create(); err != nil || again != id {
		t.Fatal(again, err)
	}
	for _, bad := range []catalog.ProjectEdit{{Name: "other", Owner: "owner"}, {Name: "other", Members: []string{"agent"}}, {ID: id, Name: "edited", ExpectedVersion: 1}, {Name: "other", Archived: true}} {
		if _, err := c.SaveProject(f.ctx, token, "bad", bad); !errors.Is(err, az.ErrForbidden) {
			t.Fatal(bad, err)
		}
	}
	if err := f.deactivate(t, "lead"); err != nil {
		t.Fatal(err)
	}
	if _, err := create(); !errors.Is(err, az.ErrForbidden) {
		t.Fatal("replay after owner deactivation", err)
	}
}
