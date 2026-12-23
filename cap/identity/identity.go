// Package identity defines trusted local identity without ORM dependencies.
package identity

import (
	"context"
	"errors"
	"time"
)

var ErrUnauthenticated = errors.New("invalid or expired credential")

type Principal struct {
	Tenant  string
	ID      string
	Kind    string // human or agent
	OwnerID string // attribution for explicit business rules, never blanket delegation
	// Name is an optional display name; empty shows the ID. Business facts,
	// audit and history use ID only.
	Name string
	// CredentialID is set by authentication: the credential this request used.
	// It is the only verifiable identity of a running Agent instance.
	CredentialID string
	// Via names the trusted integration that vouched for this principal; it is
	// empty for credential authentication and only recorded in audit.
	Via string
}
type Credential struct {
	ParentCredentialID string
	ID                 string
	Principal          Principal
	Digest             string
	ExpiresAt          time.Time
	Revoked            bool
	// Session marks a credential created by password login. Changing a
	// password revokes sessions only; issued credentials stay valid.
	Session bool
}
type Authenticator interface {
	Authenticate(ctx context.Context, secret string) (Principal, error)
}

// Voucher lets a trusted integration act as a verified human for a short time.
// It fails with fault.ErrNotFound for an unknown subject and
// authorization.ErrForbidden for a non-human one.
type Voucher interface {
	Vouch(ctx context.Context, tenant, subject, via string) (token string, release func(), err error)
}

// CredentialLookup is the authentication consumer's sole storage capability.
type CredentialLookup interface {
	FindCredential(ctx context.Context, digest string) (Credential, error)
}

// Principals is the cohesive directory and registration capability used by administration.
type PrincipalReader interface {
	Resolve(ctx context.Context, tenant, subject string) (Principal, error)
}
type Principals interface {
	PrincipalReader
	// PrincipalNames includes disabled identities and excludes the given subject.
	PrincipalNames(ctx context.Context, tenant, kind, owner, exclude string) ([]string, error)
	CreatePrincipal(ctx context.Context, value Principal) error
	// RenamePrincipal sets the display name; fault.ErrNotFound when absent.
	RenamePrincipal(ctx context.Context, tenant, subject, name string) error
}
type Credentials interface {
	// PersonalExpiry verifies an issued personal key, excluding browser sessions.
	PersonalExpiry(context.Context, Principal) (time.Time, error)
	RenewAgentSession(ctx context.Context, agent Principal, parentID, sessionID string, expiresAt time.Time) error
	SaveCredential(ctx context.Context, value Credential) error
	RevokeCredential(ctx context.Context, tenant, credentialID string) error
	RevokeSubjectCredentials(ctx context.Context, tenant, subject string) error
	RevokeSubjectSessions(ctx context.Context, tenant, subject string) error
	// RevokeSubjectIssued revokes the subject's issued credentials, never its login sessions.
	RevokeSubjectIssued(ctx context.Context, tenant, subject string) error
}

// BootstrapClaim belongs exclusively to the offline administration entry point.
type BootstrapClaim interface {
	ClaimBootstrap(ctx context.Context) error
}

// Passwords stores only salted password hashes, keyed by tenant and human subject.
type Passwords interface {
	PasswordHash(ctx context.Context, tenant, subject string) (string, error)
	SetPasswordHash(ctx context.Context, tenant, subject, hash string) error
	// SingleLoginTenant is used only when deployment has not configured loginTenant.
	// Ambiguous multi-tenant deployments must configure an explicit login scope.
	SingleLoginTenant(ctx context.Context) (string, error)
}
