package task

import (
	"context"

	az "github.com/lengzhao/taskloom/cap/authorization"
	capcommand "github.com/lengzhao/taskloom/cap/command"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/task"
	api "github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/runtime/command"
	"github.com/lengzhao/taskloom/runtime/taskcmd"
)

// InitialScope applies deployment limits to Agent owners. A non-owner creator can defer the same choice
// allowed at creation only while still an explicit participant.
func (s *Service) InitialScope(ctx context.Context, p identity.Principal, t task.Task) (string, error) {
	if p.Kind != "agent" || s.c.AgentAssign == AgentAssignNone {
		return "", nil
	}
	if p.ID == t.Owner {
		return s.c.AgentAssign, nil
	}
	ok, err := s.d.Participants.HasParticipant(ctx, az.Participant{Tenant: p.Tenant, TaskID: t.ID, Subject: p.ID})
	if err != nil || !ok {
		return "", err
	}
	first, err := s.d.Commits.List(ctx, p.Tenant, t.ID, 0, 1)
	if err != nil || len(first) == 0 || first[0].Kind != "task.created" || first[0].Author != p.ID {
		return "", err
	}
	return s.c.AgentAssign, nil
}

func (s *Service) AssignInitial(ctx context.Context, token, key string, in api.InitialAssignment) error {
	var t task.Task
	req := capcommand.Request{Token: token, Key: key, Operation: "task.assign_initial", Resource: in.TaskID}
	req.Authorize = func(tx context.Context, p identity.Principal) error {
		if err := s.d.Authorization.Check(tx, p, "task.read", in.TaskID); err != nil {
			return err
		}
		var err error
		t, err = s.d.Tasks.GetTask(tx, p.Tenant, in.TaskID)
		if err != nil {
			return err
		}
		if p.Kind == "agent" {
			scope, err := s.InitialScope(tx, p, t)
			if err != nil {
				return err
			}
			if scope == "" {
				return az.ErrForbidden
			}
		}
		return s.mayAssign(tx, p, t.ID, in.Subject)
	}
	_, err := command.Run(ctx, s.d.Commands, req, in, func(tx context.Context, p identity.Principal) ([]byte, error) {
		if err := s.d.Assigner.AssignUnassigned(tx, p.Tenant, t.ID, in.Subject, p.ID); err != nil {
			return nil, err
		}
		_, err := taskcmd.Finish(tx, s.d.Flow, s.d.Events, t)
		return []byte("{}"), err
	})
	return err
}
