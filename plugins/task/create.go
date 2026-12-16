package task

import (
	"context"
	"encoding/json"

	capcommand "github.com/lengzhao/taskloom/cap/command"

	az "github.com/lengzhao/taskloom/cap/authorization"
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
		var parent task.Task
		if in.ParentID != "" {
			var err error
			parent, err = s.d.Tasks.GetTask(tx, p.Tenant, in.ParentID)
			if err != nil {
				return nil, err
			}
			if p.Kind == "agent" {
				if _, err = s.d.Executor.Hold(tx, p, p.Tenant, parent.ID); err != nil {
					return nil, err
				}
			}
			if err = s.d.Flow.CheckSplit(tx, parent); err != nil {
				return nil, err
			}
		}
		owner, e := s.creationOwner(tx, p, in, parent)
		if e != nil {
			return nil, e
		}
		project := in.ProjectID
		if project == "" {
			project = parent.ProjectID
		}
		if project == "" {
			return nil, fault.Input(fault.CodeRequired, "ProjectID")
		}
		if project != parent.ProjectID {
			if err := s.projectOpen(tx, p, project); err != nil {
				return nil, err
			}
		}
		tags, e := s.tags(tx, p.Tenant, nil, in.Tags, nil)
		if e != nil {
			return nil, e
		}
		childID := id()
		if in.ParentID != "" {
			if _, err := s.append(tx, p, parent, plan.KindChanged, "新增子任务 "+childID, ""); err != nil {
				return nil, err
			}
			if err := s.event(tx, parent); err != nil {
				return nil, err
			}
		}
		t := task.Task{ParentID: in.ParentID, ProjectID: project, Tenant: p.Tenant, ID: childID, Title: in.Title, Goal: in.Goal, Criteria: in.Criteria, Owner: owner, Tags: tags}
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
			if e := s.d.Assigner.AssignUnassigned(tx, p.Tenant, t.ID, in.Assignee, p.ID); e != nil {
				return nil, e
			}
		}
		if in.ParentID != "" && p.Kind == "agent" {
			if e := s.d.Executor.RecordProgress(tx, p, p.Tenant, in.ParentID); e != nil {
				return nil, e
			}
		}
		if e := s.event(tx, t); e != nil {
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

// creationOwner defaults an Agent's subtask to the parent owner.
func (s *Service) creationOwner(ctx context.Context, p identity.Principal, in api.Create, parent task.Task) (string, error) {
	owner := p.ID
	switch p.Kind {
	case "human":
	case "agent":
		owner = p.OwnerID
		if in.ParentID != "" {
			owner = parent.Owner
		}
	default:
		return "", az.ErrForbidden
	}
	if in.Owner == "" {
		if p.Kind == "agent" && in.ParentID == "" {
			ok, e := s.person(ctx, p.Tenant, owner)
			if e != nil {
				return "", e
			}
			if !ok {
				// The Agent's owner has left; someone must answer for the task.
				return "", fault.Input("owner_ambiguous", "Owner")
			}
		}
		return owner, nil
	}
	ok, e := s.person(ctx, p.Tenant, in.Owner)
	if e != nil {
		return "", e
	}
	if !ok {
		return "", fault.Input("owner_not_person", "Owner")
	}
	return in.Owner, nil
}

// person says whether subject is an active human member.
func (s *Service) person(ctx context.Context, tenant, subject string) (bool, error) {
	if subject == "" {
		return false, nil
	}
	people, e := s.d.Members.ListActiveMembers(ctx, tenant, az.MemberQuery{Subject: subject, Kind: "human"})
	return len(people) == 1, e
}

// projectOpen checks that p may file a task under project id: the project is
// not archived, and access allows project.file (filing shares the task with
// the project's people).
func (s *Service) projectOpen(ctx context.Context, p identity.Principal, id string) error {
	project, e := s.d.Catalog.GetProject(ctx, p.Tenant, id)
	if e != nil {
		return e
	}
	if project.Archived {
		return fault.Conflict("project_archived")
	}
	return s.d.Authorization.Check(ctx, p, "project.file", id)
}
