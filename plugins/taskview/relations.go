package taskview

import (
	"context"
	"errors"

	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/task"
	"github.com/lengzhao/taskloom/cap/taskview"
)

// Only the owner sees a plan action, and only for children they can read.
func planAction(p identity.Principal, t task.Task, v *taskview.Snapshot) {
	if !v.Position.WaitingOnSubtasks || v.NextActor != "" || p.ID != t.Owner || p.Kind != "human" {
		return
	}
	for _, c := range v.Children {
		if c.Required && c.Status == flow.PhaseCancelled {
			v.NextActor = taskview.ActorOwner
			return
		}
	}
}

// relations fills the direct parent and subtasks the viewer may read.
func (s *Query) relations(ctx context.Context, p identity.Principal, t task.Task, out *taskview.Snapshot) error {
	view := func(id string, required bool) (*taskview.PlanTask, error) {
		if ok, err := s.allowed(ctx, p, "task.read", id); !ok {
			return nil, err
		}
		other, e := s.d.Tasks.GetTask(ctx, t.Tenant, id)
		if e != nil {
			return nil, e
		}
		pos, e := s.d.Flow.Read(ctx, other)
		if e != nil {
			return nil, e
		}
		return &taskview.PlanTask{TaskID: other.ID, Title: other.Title, Required: required, Status: pos.Status, State: pos.State}, nil
	}
	l, e := s.d.Plan.Parent(ctx, t.Tenant, t.ID)
	if e == nil {
		if out.Parent, e = view(l.ParentID, l.Required); e != nil {
			return e
		}
	} else if !errors.Is(e, fault.ErrNotFound) {
		return e
	}
	children, e := s.d.Plan.Children(ctx, t.Tenant, t.ID)
	if e != nil {
		return e
	}
	for _, c := range children {
		v, e := view(c.ChildID, c.Required)
		if e != nil {
			return e
		}
		if v == nil {
			out.HiddenRequired = out.HiddenRequired || c.Required
			continue
		}
		out.Children = append(out.Children, *v)
	}
	return nil
}
