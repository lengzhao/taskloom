package security

import (
	"context"
	"encoding/json"
	"time"

	"github.com/lengzhao/taskloom/cap/authorization"
	capcommand "github.com/lengzhao/taskloom/cap/command"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/identity"
	api "github.com/lengzhao/taskloom/cap/security"
	"github.com/lengzhao/taskloom/runtime/command"
)

func (s *Service) OpenAgentSession(ctx context.Context, token, key, subject string) (api.Issued, error) {
	return s.agentSession(ctx, token, key, subject, "")
}
func (s *Service) RenewAgentSession(ctx context.Context, token, key, subject, id string) (api.Issued, error) {
	if id == "" {
		return api.Issued{}, fault.Input(fault.CodeInvalid, "session")
	}
	return s.agentSession(ctx, token, key, subject, id)
}

// Unlike long-term issuance even an administrator may only lease their own Agents.
// Recheck the source and both memberships before receipt replay.
func (s *Service) agentSession(ctx context.Context, token, key, subject, id string) (api.Issued, error) {
	op := "agent.session.open"
	if id != "" {
		op = "agent.session.renew"
	}
	var agent identity.Principal
	var expiry time.Time
	req := capcommand.Request{Token: token, Key: key, Resource: subject, Operation: op}
	req.Authorize = func(tx context.Context, actor identity.Principal) error {
		if actor.Kind != "human" || actor.Via != "" || actor.CredentialID == "" {
			return authorization.ErrForbidden
		}
		p, err := s.ownAgent(tx, actor, subject)
		if err != nil {
			return err
		}
		if p.OwnerID != actor.ID {
			return authorization.ErrForbidden
		}
		for _, member := range []string{actor.ID, subject} {
			m, err := s.d.Members.GetMember(tx, actor.Tenant, member)
			if err != nil || !m.Active || (m.Role != "admin" && m.Role != "member") {
				return authorization.ErrForbidden
			}
		}
		limit, err := s.d.Credentials.PersonalExpiry(tx, actor)
		if err != nil {
			return authorization.ErrForbidden
		}
		expiry = time.Now().UTC().Add(time.Hour)
		if expiry.After(limit) {
			expiry = limit
		}
		agent = p
		return nil
	}
	var secret string
	raw, err := command.Run(ctx, s.d.Commands, req, id, func(tx context.Context, actor identity.Principal) ([]byte, error) {
		out := api.Issued{ID: id, ExpiresAt: expiry}
		if id == "" {
			c, issued, err := credential(agent, expiry)
			if err != nil {
				return nil, err
			}
			c.ParentCredentialID = actor.CredentialID
			if err = s.d.Credentials.SaveCredential(tx, c); err != nil {
				return nil, err
			}
			out.ID, secret = c.ID, issued.Secret
		} else if err := s.d.Credentials.RenewAgentSession(tx, agent, actor.CredentialID, id, expiry); err != nil {
			return nil, err
		}
		return json.Marshal(out)
	})
	var out api.Issued
	if err != nil {
		return out, err
	}
	if err = json.Unmarshal(raw, &out); err != nil {
		return out, fault.ErrUnavailable
	}
	out.Secret = secret
	return out, nil
}
