package security

import (
	"context"
	"errors"

	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/record"
	capsecurity "github.com/lengzhao/taskloom/cap/security"
	domain "github.com/lengzhao/taskloom/domain/security"
)

// ExternalLogin provisions a person on first sight and starts a session. The
// provider has already verified them outside any transaction; here every write
// shares one. A later login never rewrites the display name, and an inactive
// member is not reactivated.
func (s *Service) ExternalLogin(ctx context.Context, in capsecurity.ExternalLoginInput) (capsecurity.Issued, error) {
	if !domain.External(in.Subject) || !valid(in.Subject) {
		return capsecurity.Issued{}, identity.ErrUnauthenticated
	}
	// Only an existing, single tenant is joined: provisioning must never be
	// the act that creates a tenant.
	tenant, e := s.d.Passwords.SingleLoginTenant(ctx)
	if e != nil {
		return capsecurity.Issued{}, identity.ErrUnauthenticated
	}
	issued, e := s.externalLogin(ctx, tenant, in)
	// Two first logins raced: the loser's insert hit the unique key. Running
	// again finds the winner's principal and only signs in.
	if errors.Is(e, fault.ErrConflict) {
		issued, e = s.externalLogin(ctx, tenant, in)
	}
	return issued, e
}

func (s *Service) externalLogin(ctx context.Context, tenant string, in capsecurity.ExternalLoginInput) (capsecurity.Issued, error) {
	var issued capsecurity.Issued
	e := s.d.Transactions.Do(ctx, func(tx context.Context) error {
		p, e := s.d.Principals.Resolve(tx, tenant, in.Subject)
		if errors.Is(e, fault.ErrNotFound) {
			name, ok := domain.ValidName(in.Name)
			if !ok {
				name = ""
			}
			p = identity.Principal{Tenant: tenant, ID: in.Subject, Kind: "human", Name: name}
			if e = s.provision(tx, p); e != nil {
				return e
			}
		} else if e != nil {
			return e
		}
		issued, e = s.startSession(tx, p)
		return e
	})
	return issued, e
}

func (s *Service) provision(tx context.Context, p identity.Principal) error {
	if e := s.d.Principals.CreatePrincipal(tx, p); e != nil {
		return e
	}
	if e := s.d.Members.SetMember(tx, az.Member{Tenant: p.Tenant, Subject: p.ID, Role: "member", Active: true}); e != nil {
		return e
	}
	if e := s.d.Audit.AppendAudit(tx, record.Audit{Tenant: p.Tenant, Subject: p.ID, Operation: "identity.create", Resource: p.ID, Outcome: "committed"}); e != nil {
		return e
	}
	return s.d.Events.AppendEvent(tx, record.Event{Tenant: p.Tenant, Resource: p.ID, Kind: record.EventAccessChanged})
}
