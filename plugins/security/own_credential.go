package security

import (
	"context"
	"encoding/json"
	"time"

	capcommand "github.com/lengzhao/taskloom/cap/command"
	capsecurity "github.com/lengzhao/taskloom/cap/security"

	"github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/runtime/command"
)

// IssueOwnCredential issues the caller's own personal credential. The path is
// strictly self and human-only, administrators included. Like Issue, the
// secret is returned only on first issue; a replay returns only the ID.
func (s *Service) IssueOwnCredential(ctx context.Context, token, key, subject string, expiresAt time.Time) (capsecurity.Issued, error) {
	expiresAt = expiresAt.UTC()
	input := struct {
		Subject   string
		ExpiresAt time.Time
	}{subject, expiresAt}
	var issued capsecurity.Issued
	created := false
	req := capcommand.Request{Token: token, Key: key, Operation: "credential.self.issue", Resource: subject}
	result, err := command.Run(ctx, s.d.Commands, req, input, func(tx context.Context, actor identity.Principal) ([]byte, error) {
		if subject != actor.ID || actor.Kind != "human" {
			return nil, authorization.ErrForbidden
		}
		c, out, err := credential(actor, expiresAt)
		if err != nil {
			return nil, err
		}
		if err = s.d.Credentials.RevokeSubjectIssued(tx, actor.Tenant, actor.ID); err != nil {
			return nil, err
		}
		if err = s.d.Credentials.SaveCredential(tx, c); err != nil {
			return nil, err
		}
		issued, created = out, true
		return json.Marshal(out.ID)
	})
	if err != nil {
		return capsecurity.Issued{}, err
	}
	if !created {
		if err = json.Unmarshal(result, &issued.ID); err != nil {
			return capsecurity.Issued{}, fault.ErrUnavailable
		}
	}
	return issued, nil
}

// RevokeOwnCredential revokes the caller's issued credential. Login sessions
// stay valid.
func (s *Service) RevokeOwnCredential(ctx context.Context, token, key, subject string) error {
	req := capcommand.Request{Token: token, Key: key, Operation: "credential.self.revoke", Resource: subject}
	_, err := command.Run(ctx, s.d.Commands, req, subject, func(tx context.Context, actor identity.Principal) ([]byte, error) {
		if subject != actor.ID || actor.Kind != "human" {
			return nil, authorization.ErrForbidden
		}
		return nil, s.d.Credentials.RevokeSubjectIssued(tx, actor.Tenant, actor.ID)
	})
	return err
}
