package security

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	capcommand "github.com/lengzhao/taskloom/cap/command"
	capsecurity "github.com/lengzhao/taskloom/cap/security"
	domain "github.com/lengzhao/taskloom/domain/security"

	"github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/record"
	"github.com/lengzhao/taskloom/runtime/command"
)

// maxOwnAgents caps a person's active Agents; inactive ones do not count.
const maxOwnAgents = 10

// CreateOwnAgent creates an Agent owned by the caller and returns its
// server-generated subject. The own-agent path is strictly self, even for an
// administrator. The cap is counted in the create transaction, and write
// transactions are serialized, so concurrent creates cannot exceed it.
func (s *Service) CreateOwnAgent(ctx context.Context, token, key, owner, name string) (string, error) {
	return s.CreateOwnAgentProfile(ctx, token, key, owner, capsecurity.AgentProfile{Name: name})
}

// CreateOwnAgentProfile initializes both fields before publishing the Agent.
func (s *Service) CreateOwnAgentProfile(ctx context.Context, token, key, owner string, profile capsecurity.AgentProfile) (string, error) {
	if !validChoice(profile.RuntimeChoice) {
		return "", fault.Input(fault.CodeInvalid, "Runtime")
	}
	profile.Description = strings.TrimSpace(profile.Description)
	profile.Prompt = strings.TrimSpace(profile.Prompt)
	if !validDescription(profile.Description) {
		return "", fault.Input(fault.CodeInvalid, "Description")
	}
	if !validPrompt(profile.Prompt) {
		return "", fault.Input(fault.CodeInvalid, "Prompt")
	}
	name, ok := domain.ValidName(profile.Name)
	if !ok || name == "" {
		return "", fault.Input(fault.CodeInvalid, "Name")
	}
	profile.Name = name
	input := struct {
		Owner string
		capsecurity.AgentProfile
	}{owner, profile}
	req := capcommand.Request{Token: token, Key: key, Operation: "agent.create", Resource: owner}
	result, err := command.Run(ctx, s.d.Commands, req, input, func(tx context.Context, actor identity.Principal) ([]byte, error) {
		if owner != actor.ID || actor.Kind != "human" {
			return nil, authorization.ErrForbidden
		}
		agents, err := s.d.Agents.AgentsOf(tx, actor.Tenant, actor.ID)
		if err != nil {
			return nil, err
		}
		if len(agents) >= maxOwnAgents {
			return nil, fault.Conflict("agent_limit")
		}
		var b [6]byte
		if _, err = rand.Read(b[:]); err != nil {
			return nil, errors.New("agent id entropy unavailable")
		}
		p := identity.Principal{Tenant: actor.Tenant, ID: "agent-" + hex.EncodeToString(b[:]), Kind: "agent", OwnerID: actor.ID, Name: name}
		if err = s.createPrincipal(tx, p); err != nil {
			return nil, err
		}
		if err = s.d.Members.SetMember(tx, authorization.Member{Tenant: p.Tenant, Subject: p.ID, Role: "member", Active: true}); err != nil {
			return nil, err
		}
		if profile.Description != "" {
			updated, err := s.d.Members.UpdateDescription(tx, p.Tenant, p.ID, profile.Description, 0)
			if err != nil {
				return nil, err
			}
			if !updated {
				return nil, fault.Conflict(fault.CodeVersionChanged)
			}
		}
		if profile.Prompt != "" {
			updated, err := s.d.Members.UpdatePrompt(tx, p.Tenant, p.ID, profile.Prompt, 0)
			if err != nil {
				return nil, err
			}
			if !updated {
				return nil, fault.Conflict(fault.CodeVersionChanged)
			}
		}
		if profile.Runtime != "" {
			ok, e := s.d.Members.UpdateRuntime(tx, p.Tenant, p.ID, profile.RuntimeChoice, 0)
			if e != nil {
				return nil, e
			}
			if !ok {
				return nil, fault.Conflict(fault.CodeVersionChanged)
			}
		}
		if err = s.d.Events.AppendEvent(tx, record.Event{Tenant: p.Tenant, Resource: p.ID, Kind: record.EventAccessChanged}); err != nil {
			return nil, err
		}
		return json.Marshal(p.ID)
	})
	if err != nil {
		return "", err
	}
	var subject string
	if err = json.Unmarshal(result, &subject); err != nil {
		return "", fault.ErrUnavailable
	}
	return subject, nil
}

// ownAgent resolves the target within the caller's tenant; anything but an
// Agent is refused. Ownership itself is the access rule of the operation.
func (s *Service) ownAgent(tx context.Context, actor identity.Principal, subject string) (identity.Principal, error) {
	p, err := s.d.Principals.Resolve(tx, actor.Tenant, subject)
	if errors.Is(err, fault.ErrNotFound) {
		return p, authorization.ErrForbidden
	}
	if err != nil {
		return p, err
	}
	if p.Kind != "agent" {
		return p, authorization.ErrForbidden
	}
	return p, nil
}

// IssueOwnAgent issues a credential to an active Agent the caller manages.
// As with Issue, the secret is returned only on first issue; a replay
// returns only the credential ID.
func (s *Service) IssueOwnAgent(ctx context.Context, token, key, subject string, expiresAt time.Time) (capsecurity.Issued, error) {
	expiresAt = expiresAt.UTC()
	input := struct {
		Subject   string
		ExpiresAt time.Time
	}{subject, expiresAt}
	var issued capsecurity.Issued
	created := false
	req := capcommand.Request{Token: token, Key: key, Operation: "agent.issue", Resource: subject}
	result, err := command.Run(ctx, s.d.Commands, req, input, func(tx context.Context, actor identity.Principal) ([]byte, error) {
		p, err := s.ownAgent(tx, actor, subject)
		if err != nil {
			return nil, err
		}
		member, err := s.d.Members.GetMember(tx, p.Tenant, p.ID)
		if err != nil || !member.Active {
			return nil, authorization.ErrForbidden
		}
		c, out, err := credential(p, expiresAt)
		if err != nil {
			return nil, err
		}
		if err = s.d.Credentials.RevokeSubjectIssued(tx, p.Tenant, p.ID); err != nil {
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

// RevokeOwnAgent revokes every credential of an Agent the caller manages.
func (s *Service) RevokeOwnAgent(ctx context.Context, token, key, subject string) error {
	req := capcommand.Request{Token: token, Key: key, Operation: "agent.revoke", Resource: subject}
	_, err := command.Run(ctx, s.d.Commands, req, subject, func(tx context.Context, actor identity.Principal) ([]byte, error) {
		p, err := s.ownAgent(tx, actor, subject)
		if err != nil {
			return nil, err
		}
		if err = s.d.Credentials.RevokeSubjectCredentials(tx, p.Tenant, p.ID); err != nil {
			return nil, err
		}
		return nil, s.d.Events.AppendEvent(tx, record.Event{Tenant: p.Tenant, Resource: p.ID, Kind: record.EventAccessChanged})
	})
	return err
}

// RenameOwnAgent renames an Agent the caller manages. Unlike Rename, a person
// is never a valid target.
func (s *Service) RenameOwnAgent(ctx context.Context, token, key, subject, name string) error {
	name, ok := domain.ValidName(name)
	if !ok {
		return fault.Input(fault.CodeInvalid, "Name")
	}
	input := struct{ Subject, Name string }{subject, name}
	req := capcommand.Request{Token: token, Key: key, Operation: "agent.rename", Resource: subject}
	_, err := command.Run(ctx, s.d.Commands, req, input, func(tx context.Context, actor identity.Principal) ([]byte, error) {
		p, err := s.ownAgent(tx, actor, subject)
		if err != nil {
			return nil, err
		}
		if err = s.renamePrincipal(tx, p.Tenant, p.ID, name); err != nil {
			return nil, err
		}
		return nil, s.d.Events.AppendEvent(tx, record.Event{Tenant: p.Tenant, Resource: p.ID, Kind: record.EventAccessChanged})
	})
	return err
}

// SetOwnAgentActive deactivates or re-enables an Agent the caller manages.
// An Agent is always an ordinary member.
func (s *Service) SetOwnAgentActive(ctx context.Context, token, key, subject string, active bool) error {
	input := struct {
		Subject string
		Active  bool
	}{subject, active}
	req := capcommand.Request{Token: token, Key: key, Operation: "agent.activate", Resource: subject}
	_, err := command.Run(ctx, s.d.Commands, req, input, func(tx context.Context, actor identity.Principal) ([]byte, error) {
		p, err := s.ownAgent(tx, actor, subject)
		if err != nil {
			return nil, err
		}
		if active {
			// Re-enabling counts toward the owner's cap, whoever re-enables.
			member, err := s.d.Members.GetMember(tx, p.Tenant, p.ID)
			if err != nil {
				return nil, err
			}
			if !member.Active {
				agents, err := s.d.Agents.AgentsOf(tx, p.Tenant, p.OwnerID)
				if err != nil {
					return nil, err
				}
				if len(agents) >= maxOwnAgents {
					return nil, fault.Conflict("agent_limit")
				}
			}
		}
		if err = s.d.Members.SetMember(tx, authorization.Member{Tenant: p.Tenant, Subject: p.ID, Role: "member", Active: active}); err != nil {
			return nil, err
		}
		return nil, s.d.Events.AppendEvent(tx, record.Event{Tenant: p.Tenant, Resource: p.ID, Kind: record.EventAccessChanged})
	})
	return err
}
