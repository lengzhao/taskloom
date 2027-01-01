package security

import (
	"context"

	capcommand "github.com/lengzhao/taskloom/cap/command"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/record"
	"github.com/lengzhao/taskloom/runtime/command"
)

func (s *Service) SetLarkOwnerMention(ctx context.Context, token, key, subject string, enabled bool, version int64) error {
	if version < 0 || subject == "" {
		return fault.Input(fault.CodeInvalid, "LarkMentionVersion")
	}
	req := capcommand.Request{Token: token, Key: key, Operation: "account.lark-mention", Resource: subject}
	_, err := command.Run(ctx, s.d.Commands, req, struct {
		Subject string
		Enabled bool
		Version int64
	}{subject, enabled, version}, func(tx context.Context, p identity.Principal) ([]byte, error) {
		ok, e := s.d.Members.UpdateLarkOwnerMention(tx, p.Tenant, subject, enabled, version)
		if e != nil {
			return nil, e
		}
		if !ok {
			return nil, fault.Conflict(fault.CodeVersionChanged)
		}
		return nil, s.d.Events.AppendEvent(tx, record.Event{Tenant: p.Tenant, Resource: subject, Kind: record.EventAccessChanged})
	})
	return err
}
