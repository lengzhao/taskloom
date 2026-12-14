package task

import (
	"context"
	"encoding/json"

	capcommand "github.com/lengzhao/taskloom/cap/command"

	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/plan"
	"github.com/lengzhao/taskloom/cap/task"
	api "github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/runtime/command"
)

func (s *Service) Create(ctx context.Context, token, key string, in api.Create) (api.Ref, error) {
	var out api.Ref
	if in.Acceptance != "" && in.Acceptance != flow.AcceptanceManual && in.Acceptance != flow.AcceptanceNone {
		return out, fault.Input(fault.CodeInvalid, "Acceptance")
	}
	if in.Required && in.ParentID == "" {
		// Required describes a relation that would not exist.
		return out, fault.Input("relation_needs_parent", "ParentID")
	}
	p, e := s.actor(ctx, token)
	if e != nil {
		return out, e
	}
	// People and Agents create through the same command; a top-level task
	// and a subtask differ only in ParentID.
	req := capcommand.Request{Token: token, Key: key, Operation: "task.create", Resource: p.Tenant}
	if in.ParentID != "" {
		// Creating under a parent changes the parent's plan, so it also needs
		// planning rights there; checked again before any replay.
		req.Authorize = func(tx context.Context, actor identity.Principal) error {
			if actor.Kind == "agent" {
				// An Agent splits only the task it executes; the command
				// checks it holds the current execution.
				return s.d.Authorization.Check(tx, actor, "task.split", in.ParentID)
			}
			if e := s.d.Authorization.Check(tx, actor, "task.create", actor.Tenant); e != nil {
				return e
			}
			return s.d.Authorization.Check(tx, actor, "task.plan", in.ParentID)
		}
	}
	b, e := command.Run(ctx, s.d.Commands, req, in, func(tx context.Context, p identity.Principal) ([]byte, error) {
		if e := validTitle(in.Title); e != nil {
			return nil, e
		}
		if e := validBasis(in.Goal, in.Criteria); e != nil {
			return nil, e
		}
		owner, held, e := s.creation(tx, p, in)
		if e != nil {
			return nil, e
		}
		project, e := s.creationProject(tx, p, in)
		if e != nil {
			return nil, e
		}
		tags, e := s.tags(tx, p.Tenant, nil, in.Tags, nil)
		if e != nil {
			return nil, e
		}
		t := task.Task{ProjectID: project, Tenant: p.Tenant, ID: id(), Title: in.Title, Goal: in.Goal, Criteria: in.Criteria, Owner: owner, BasisVersion: 1, Tags: tags}
		if e := s.d.Tasks.CreateTask(tx, t); e != nil {
			return nil, e
		}
		acceptance := in.Acceptance
		if acceptance == "" && p.Kind == "agent" {
			// The person answers for the task the Agent split; its steps
			// complete on a valid result unless the Agent asks for review.
			acceptance = flow.AcceptanceNone
		}
		if _, e := s.d.Flow.Initialize(tx, t, acceptance); e != nil {
			return nil, e
		}
		if _, e := s.append(tx, p, t, "task.created", in.Title, ""); e != nil {
			return nil, e
		}
		if in.Assignee != "" {
			if e := s.mayAssign(tx, p, t.ID, in.Assignee); e != nil {
				return nil, e
			}
			if e := s.d.Assigner.AssignCreated(tx, p.Tenant, t.ID, in.Assignee, p.ID); e != nil {
				return nil, e
			}
		}
		if in.ParentID != "" {
			// The placement announces the new task and its parent itself.
			if e := s.d.Placer.Apply(tx, p, plan.Placement{ChildID: t.ID, ParentID: in.ParentID, Required: in.Required}); e != nil {
				return nil, e
			}
			if held != nil {
				if e := s.d.Executor.Follow(tx, *held); e != nil {
					return nil, e
				}
			}
		} else if e := s.event(tx, t); e != nil {
			return nil, e
		}
		// A creator who does not own the task follows it as a participant.
		if owner != p.ID {
			if e := s.d.Participants.SetParticipant(tx, az.Participant{Tenant: p.Tenant, TaskID: t.ID, Subject: p.ID}, true); e != nil {
				return nil, e
			}
		}
		return json.Marshal(api.Ref{TaskID: t.ID})
	})
	if e == nil {
		e = json.Unmarshal(b, &out)
	}
	return out, e
}

// mayAssign decides whether the creator may assign the task it just created:
// a person needs assignment rights on it, an Agent the deployment's policy.
func (s *Service) mayAssign(ctx context.Context, p identity.Principal, taskID, subject string) error {
	if p.Kind != "agent" {
		return s.d.Authorization.Check(ctx, p, "execution.assign", taskID)
	}
	switch s.c.AgentAssign {
	case AgentAssignAny:
		return nil
	case AgentAssignSelf:
		if subject == p.ID {
			return nil
		}
	}
	return az.ErrForbidden
}

// creation decides who owns a new task; a top-level task and a subtask
// differ only in ParentID. Owner may name any active person. Otherwise a
// person owns what they create; an Agent's subtask belongs to the parent's
// owner and its top-level task to the Agent's own owner. An Agent creates
// subtasks only under the task it holds the current execution of, returned
// so that execution can follow the parent's basis.
func (s *Service) creation(ctx context.Context, p identity.Principal, in api.Create) (string, *execution.Execution, error) {
	var held *execution.Execution
	owner := p.ID
	switch p.Kind {
	case "human":
	case "agent":
		owner = p.OwnerID
		if in.ParentID != "" {
			v, e := s.d.Executor.Hold(ctx, p, p.Tenant, in.ParentID)
			if e != nil {
				return "", nil, e
			}
			parent, e := s.d.Tasks.GetTask(ctx, p.Tenant, in.ParentID)
			if e != nil {
				return "", nil, e
			}
			held, owner = &v, parent.Owner
		}
	default:
		return "", nil, az.ErrForbidden
	}
	if in.Owner == "" {
		if p.Kind == "agent" && in.ParentID == "" {
			ok, e := s.person(ctx, p.Tenant, owner)
			if e != nil {
				return "", nil, e
			}
			if !ok {
				// The Agent's owner has left; someone must answer for the task.
				return "", nil, fault.Input("owner_ambiguous", "Owner")
			}
		}
		return owner, held, nil
	}
	ok, e := s.person(ctx, p.Tenant, in.Owner)
	if e != nil {
		return "", nil, e
	}
	if !ok {
		return "", nil, fault.Input("owner_not_person", "Owner")
	}
	return in.Owner, held, nil
}

// person says whether subject is an active human member.
func (s *Service) person(ctx context.Context, tenant, subject string) (bool, error) {
	if subject == "" {
		return false, nil
	}
	people, e := s.d.Members.ListActiveMembers(ctx, tenant, az.MemberQuery{Subject: subject, Kind: "human"})
	return len(people) == 1, e
}

// creationProject decides the project a new task is filed under; it never
// changes afterwards. A requested project needs filing rights there, unless it
// is the parent's own. A subtask that names none shares its parent's project:
// the parent is already shared with that project's people, so it needs no
// filing rights, even when that project is archived.
func (s *Service) creationProject(ctx context.Context, p identity.Principal, in api.Create) (string, error) {
	if in.ParentID == "" {
		return in.ProjectID, s.projectOpen(ctx, p, in.ProjectID)
	}
	parent, e := s.d.Tasks.GetTask(ctx, p.Tenant, in.ParentID)
	if e != nil {
		return "", e
	}
	if in.ProjectID == "" || in.ProjectID == parent.ProjectID {
		return parent.ProjectID, nil
	}
	return in.ProjectID, s.projectOpen(ctx, p, in.ProjectID)
}

// projectOpen checks that p may file a task under project id: the project is
// not archived, and access allows project.file (filing shares the task with
// the project's people).
func (s *Service) projectOpen(ctx context.Context, p identity.Principal, id string) error {
	if id == "" {
		return nil
	}
	project, e := s.d.Catalog.GetProject(ctx, p.Tenant, id)
	if e != nil {
		return e
	}
	if project.Archived {
		return fault.Conflict("project_archived")
	}
	return s.d.Authorization.Check(ctx, p, "project.file", id)
}
