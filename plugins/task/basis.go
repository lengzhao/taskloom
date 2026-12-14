package task

import (
	"context"
	"encoding/json"
	"strings"

	capcommand "github.com/lengzhao/taskloom/cap/command"

	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/task"
	api "github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/runtime/command"
)

// validTitle checks the task's name, which is outside the basis.
func validTitle(title string) error {
	switch {
	case strings.TrimSpace(title) == "":
		return fault.Input(fault.CodeRequired, "Title")
	case len(title) > 200:
		return fault.Input("too_long", "Title")
	}
	return nil
}

// validBasis names the first basis field at fault.
func validBasis(goal, criteria string) error {
	switch {
	case strings.TrimSpace(goal) == "":
		return fault.Input(fault.CodeRequired, "Goal")
	case len(goal) > 20000:
		return fault.Input("too_long", "Goal")
	case len(criteria) > 20000:
		return fault.Input("too_long", "Criteria")
	}
	return nil
}

func (s *Service) Edit(ctx context.Context, token, key string, in api.Edit) (api.Ref, error) {
	var out api.Ref
	b, e := command.Run(ctx, s.d.Commands, capcommand.Request{Token: token, Key: key, Operation: "task.edit", Resource: in.TaskID}, in, func(tx context.Context, p identity.Principal) ([]byte, error) {
		t, e := s.d.Tasks.GetTask(tx, p.Tenant, in.TaskID)
		if e != nil {
			return nil, e
		}
		if t.BasisVersion != in.BasisVersion {
			return nil, fault.Conflict(fault.CodeBasisChanged)
		}
		if e := validBasis(in.Goal, in.Criteria); e != nil {
			return nil, e
		}
		// The basis may change at any time on an active task: a claim or result
		// made on the old basis can no longer submit or complete.
		if pos, e := s.d.Flow.Read(tx, t); e != nil {
			return nil, e
		} else if pos.Status != flow.PhaseActive {
			return nil, fault.Conflict(fault.CodeTaskNotActive)
		}
		// Saving the same text changes nothing, so no version advances and no
		// claim or result is invalidated.
		if in.Goal == t.Goal && in.Criteria == t.Criteria {
			return json.Marshal(api.Ref{TaskID: t.ID})
		}
		t, e = s.d.Tasks.UpdateBasis(tx, task.BasisChange{Tenant: p.Tenant, TaskID: in.TaskID, Goal: in.Goal, Criteria: in.Criteria})
		if e != nil {
			return nil, e
		}
		// A person handling the task works on the new basis at once; an Agent claims again.
		if e = s.d.Assigner.FollowBasis(tx, p.Tenant, t.ID); e != nil {
			return nil, e
		}
		if _, e = s.d.Flow.Refresh(tx, t); e != nil {
			return nil, e
		}
		body, _ := json.Marshal(in)
		if _, e = s.append(tx, p, t, "task.basis", string(body), ""); e != nil {
			return nil, e
		}
		if e = s.event(tx, t); e != nil {
			return nil, e
		}
		return json.Marshal(api.Ref{TaskID: t.ID})
	})
	if e == nil {
		e = json.Unmarshal(b, &out)
	}
	return out, e
}

// Rename changes only the task's name: it needs the rights to edit the task,
// keeps the basis version, so no execution, result or review is affected, and
// refuses a caller whose SeenTitle is no longer current.
func (s *Service) Rename(ctx context.Context, token, key string, in api.Rename) (api.Ref, error) {
	var out api.Ref
	req := capcommand.Request{Token: token, Key: key, Operation: "task.rename", Resource: in.TaskID, Authorize: func(tx context.Context, actor identity.Principal) error {
		return s.d.Authorization.Check(tx, actor, "task.edit", in.TaskID)
	}}
	b, e := command.Run(ctx, s.d.Commands, req, in, func(tx context.Context, p identity.Principal) ([]byte, error) {
		t, e := s.d.Tasks.GetTask(tx, p.Tenant, in.TaskID)
		if e != nil {
			return nil, e
		}
		if t.Title != in.SeenTitle {
			return nil, fault.Conflict(fault.CodeVersionChanged)
		}
		if e := validTitle(in.Title); e != nil {
			return nil, e
		}
		if pos, e := s.d.Flow.Read(tx, t); e != nil {
			return nil, e
		} else if pos.Status != flow.PhaseActive {
			return nil, fault.Conflict(fault.CodeTaskNotActive)
		}
		if in.Title == t.Title {
			return json.Marshal(api.Ref{TaskID: t.ID})
		}
		if t, e = s.d.Tasks.Rename(tx, p.Tenant, t.ID, in.Title); e != nil {
			return nil, e
		}
		if _, e = s.append(tx, p, t, "task.renamed", in.Title, ""); e != nil {
			return nil, e
		}
		if e = s.event(tx, t); e != nil {
			return nil, e
		}
		return json.Marshal(api.Ref{TaskID: t.ID})
	})
	if e == nil {
		e = json.Unmarshal(b, &out)
	}
	return out, e
}
