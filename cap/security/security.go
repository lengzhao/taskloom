package security

import (
	"context"
	"github.com/lengzhao/taskloom/cap/identity"
	"time"

	"github.com/lengzhao/taskloom/cap/authorization"
)

// AgentProfile supplies initial owner-managed fields. Empty fields start at version zero.
type AgentProfile struct {
	authorization.RuntimeChoice
	Name        string
	Description string `json:",omitempty"`
	Prompt      string `json:",omitempty"`
}

// Administration exposes ordinary authenticated administration, never bootstrap/recovery.
type Administration interface {
	CreateOwnAgentProfile(context.Context, string, string, string, AgentProfile) (string, error)
	SetLarkOwnerMention(ctx context.Context, token, key, subject string, enabled bool, version int64) error
	SetRuntime(context.Context, string, string, string, authorization.RuntimeChoice, int64) error
	ReportRuntime(context.Context, string, string, string, string, int64) error
	CreateUser(ctx context.Context, credential, key string, value UserInput) error
	SetPassword(ctx context.Context, credential, key string, value PasswordInput) error
	ChangePassword(ctx context.Context, credential, key string, value ChangePasswordInput) error
	Login(ctx context.Context, value LoginInput) (Issued, error)
	// Logout revokes the credential it is called with, ending that session only.
	Logout(ctx context.Context, credential string) error
	SetMember(ctx context.Context, credential, idempotencyKey string, value authorization.Member) error
	Create(ctx context.Context, credential, idempotencyKey string, value identity.Principal) error
	Issue(ctx context.Context, credential, idempotencyKey string, value IssueInput) (Issued, error)
	Revoke(ctx context.Context, credential, idempotencyKey string, value RevokeInput) error
	SetDescription(ctx context.Context, credential, key, subject, description string, version int64) error
	SetPrompt(ctx context.Context, credential, key, subject, prompt string, version int64) error
	// Rename sets a display name; the caller renames itself or is an administrator.
	Rename(ctx context.Context, credential, idempotencyKey string, value RenameInput) error
	// CreateOwnAgent creates an Agent owned by the caller, who must be owner,
	// and returns its server-generated subject. A person has at most 10
	// active Agents (fault.Conflict "agent_limit").
	CreateOwnAgent(ctx context.Context, credential, idempotencyKey, owner, name string) (string, error)
	OpenAgentSession(ctx context.Context, credential, key, subject string) (Issued, error)
	RenewAgentSession(ctx context.Context, credential, key, subject, sessionID string) (Issued, error)
	// IssueOwnAgent issues a credential to an active Agent the caller owns
	// (or, for an administrator, any Agent); a replay returns only the ID.
	IssueOwnAgent(ctx context.Context, credential, idempotencyKey, subject string, expiresAt time.Time) (Issued, error)
	// RevokeOwnAgent revokes every credential of an Agent the caller manages.
	RevokeOwnAgent(ctx context.Context, credential, idempotencyKey, subject string) error
	// SetOwnAgentActive deactivates or re-enables an Agent the caller manages.
	SetOwnAgentActive(ctx context.Context, credential, idempotencyKey, subject string, active bool) error
	// IssueOwnCredential issues the caller's own personal credential,
	// replacing the previous issued one; login sessions are kept. subject must
	// be the caller, a person. A replay returns only the ID.
	IssueOwnCredential(ctx context.Context, credential, idempotencyKey, subject string, expiresAt time.Time) (Issued, error)
	// RevokeOwnCredential revokes the caller's issued credential, not sessions.
	RevokeOwnCredential(ctx context.Context, credential, idempotencyKey, subject string) error
	// RenameOwnAgent sets the display name of an Agent the caller manages;
	// a person is never a valid target.
	RenameOwnAgent(ctx context.Context, credential, idempotencyKey, subject, name string) error
}

// ExternalLogin admits a person an external provider has just verified. Only
// the external login module consumes it; it is never an HTTP route itself.
type ExternalLogin interface {
	ExternalLogin(ctx context.Context, value ExternalLoginInput) (Issued, error)
}

// ExternalLoginInput names the verified person. Subject is
// "<provider>:<external ID>"; Name is only used when the person is first
// provisioned. The tenant is always the database's only one.
type ExternalLoginInput struct{ Subject, Name string }

// Issued is a newly issued credential. ExpiresAt is when the credential
// stops being accepted; a browser session cookie lasts exactly as long.
type Issued struct {
	ID, Secret string
	ExpiresAt  time.Time
}
type IssueInput struct {
	Tenant, Subject string
	ExpiresAt       time.Time
}
type RevokeInput struct{ Tenant, CredentialID string }

type UserInput struct{ Tenant, Username, Password, Name string }
type RenameInput struct{ Tenant, Subject, Name string }
type PasswordInput struct{ Tenant, Subject, Password string }
type ChangePasswordInput struct {
	PasswordInput
	CurrentPassword string
}
type LoginInput struct{ Tenant, Username, Password string }
