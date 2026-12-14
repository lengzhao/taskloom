package task

import (
	"context"

	capcommand "github.com/lengzhao/taskloom/cap/command"

	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/record"
	api "github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/runtime/command"
)

func (s *Service) SetParticipant(ctx context.Context, token, key string, in api.Participation) error {
	_, e := command.Run(ctx, s.d.Commands, capcommand.Request{Token: token, Key: key, Operation: "participant.set", Resource: in.TaskID}, in, func(tx context.Context, p identity.Principal) ([]byte, error) {
		t, e := s.d.Tasks.GetTask(tx, p.Tenant, in.TaskID)
		if e != nil {
			return nil, e
		}
		if in.Present {
			m, e := s.d.Members.GetMember(tx, p.Tenant, in.Subject)
			if e != nil || !m.Active {
				return nil, az.ErrForbidden
			}
		}
		if e = s.d.Participants.SetParticipant(tx, az.Participant{Tenant: p.Tenant, TaskID: t.ID, Subject: in.Subject, By: p.ID}, in.Present); e != nil {
			return nil, e
		}
		// Participation changes who may read the task, so every viewer refreshes access.
		return nil, s.d.Events.AppendEvent(tx, record.Event{Tenant: t.Tenant, Resource: t.ID, Kind: record.EventAccessChanged})
	})
	return e
}
