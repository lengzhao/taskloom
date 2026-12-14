package taskview

import (
	"context"

	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/task"
	"github.com/lengzhao/taskloom/cap/taskview"
)

// relations fills the direct parent and subtasks the viewer may read.
func (s *Query) relations(ctx context.Context, p identity.Principal, t task.Task, out *taskview.Snapshot) error {
	view := func(id string) (*taskview.PlanTask, error) {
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
		return &taskview.PlanTask{TaskID: other.ID, Title: other.Title, Status: pos.Status, State: pos.State}, nil
	}
	if t.ParentID != "" {
		parent, err := view(t.ParentID)
		if err != nil {
			return err
		}
		out.Parent = parent
	}
	children, e := s.d.Plan.Children(ctx, t.Tenant, t.ID)
	if e != nil {
		return e
	}
	for _, c := range children {
		v, e := view(c.ChildID)
		if e != nil {
			return e
		}
		if v == nil {
			out.HiddenChildren = true
			continue
		}
		out.Children = append(out.Children, *v)
	}
	return nil
}
