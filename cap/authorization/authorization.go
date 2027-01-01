// Package authorization defines membership and task relationships.
package authorization

import (
	"context"
	"errors"

	"github.com/lengzhao/taskloom/cap/identity"
)

var ErrForbidden = errors.New("action not permitted")

type Member struct {
	Tenant, Subject, Role string
	Active                bool
}

// Participant is one subject taking part in a task. By, on a write, is who
// explicitly added them (the participant command); every other way of joining
// (assigned, asked, creating, a former owner) leaves it empty.
type Participant struct{ Tenant, TaskID, Subject, By string }
type MemberReader interface {
	GetMember(ctx context.Context, tenant, subject string) (Member, error)
}
type MemberStore interface {
	UpdateLarkOwnerMention(ctx context.Context, tenant, subject string, enabled bool, version int64) (bool, error)
	UpdateRuntime(context.Context, string, string, RuntimeChoice, int64) (bool, error)
	ReportRuntime(context.Context, string, string, RuntimeObservation, int64) (bool, error)
	MemberReader
	UpdateDescription(ctx context.Context, tenant, subject, description string, version int64) (bool, error)
	UpdatePrompt(ctx context.Context, tenant, subject, prompt string, version int64) (bool, error)
	SetMember(ctx context.Context, value Member) error
}

// Relations is the read-only set consumed by business access checks.
type Relations interface {
	HandlesProject(ctx context.Context, tenant, project, subject string) (bool, error)
	MemberReader
	IsAssigned(ctx context.Context, tenant, taskID, subject string) (bool, error)
	// AssignedBy is who made the task's current assignment; "" when unknown
	// (no assignment, or one recorded before assigners were kept).
	AssignedBy(ctx context.Context, tenant, taskID string) (string, error)
	HasParticipant(ctx context.Context, value Participant) (bool, error)
	AgentLister
	AgentParticipation
}

// AgentLister lists the active Agents a person owns, in subject order, with
// their display names: the one definition of "a person's own Agents". An
// owner acts for their own Agents on tasks those Agents take part in (see the
// access rules); the Agent still gains nothing from its owner.
type AgentLister interface {
	AgentsOf(ctx context.Context, tenant, owner string) ([]MemberOption, error)
}

// AgentParticipation names which of a person's own active Agents (as
// AgentsOf) take part in a task, in subject order: one read where AgentsOf and
// a participation check per Agent would otherwise be needed.
type AgentParticipation interface {
	AgentParticipants(ctx context.Context, tenant, taskID, owner string) ([]string, error)
}

// ParticipantLister lists a task's current participants, the people a
// question may be addressed to besides the owner.
type ParticipantLister interface {
	ListParticipants(ctx context.Context, tenant, taskID string) ([]string, error)
}

// Inviter says who explicitly added a current participant: "" when they
// joined another way, were added before this was kept, or do not take part.
type Inviter interface {
	InvitedBy(ctx context.Context, value Participant) (string, error)
}
type ParticipantWriter interface {
	SetParticipant(ctx context.Context, value Participant, present bool) error
}

// Operation is a fixed named use case, not a configurable permission key.
// Resource is a task ID for task use cases, tenant ID for administration.
type Authorizer interface {
	Check(ctx context.Context, actor identity.Principal, operation, resourceID string) error
}

// Tenant-level roles, for modules outside the task domain that keep their
// own relation rules (the skill module group): OpTenantMember allows any
// active member, person or Agent, and OpTenantAdmin an active human
// administrator. The resource is always the caller's own tenant.
const (
	OpTenantMember = "tenant.member"
	OpTenantAdmin  = "tenant.admin"
)

// InTenant is a command's Authorize step checking op on the caller's tenant.
func InTenant(a Authorizer, op string) func(context.Context, identity.Principal) error {
	return func(ctx context.Context, p identity.Principal) error { return a.Check(ctx, p, op, p.Tenant) }
}

// MemberOption is public directory metadata, never credentials or runtime identity.
type MemberOption struct {
	LarkOwnerMuted               bool  `json:"-"`
	LarkMentionVersion           int64 `json:"-"`
	Subject, Name, Kind, OwnerID string
	DescriptionVersion           int64
	Description                  string `json:",omitempty"`
}

// MemberQuery narrows and pages the active member directory, which is ordered
// by subject. Search matches part of the subject or name; Kind is human, agent or empty
// for both; After is the last subject of the previous page; Limit 0 lists all.
// MemberQuery filters active members. Subject matches one member exactly;
// Search matches any part of the subject or display name.
type MemberQuery struct {
	Subject, Search, Kind, After string
	Limit                        int
}

// MemberDirectory is the read-only capability needed by task member selectors.
type MemberDirectory interface {
	AgentPrompt(ctx context.Context, tenant, subject string) (AgentPrompt, error)
	MemberReader
	ListActiveMembers(ctx context.Context, tenant string, q MemberQuery) ([]MemberOption, error)
	ListMembers(ctx context.Context, tenant string) ([]DirectoryMember, error)
	// ListOwnedAgents lists every Agent the owner has, inactive ones included, by subject.
	ListOwnedAgents(ctx context.Context, tenant, owner string) ([]DirectoryMember, error)
}

// DirectoryMember is administrative metadata; inactive members remain visible here.
type DirectoryMember struct {
	// Populated only by the owner-scoped listing.
	RuntimeChoice
	RuntimeVersion                     int64  `json:",omitempty"`
	RuntimeReport                      string `json:",omitempty"`
	DescriptionVersion                 int64  `json:",omitempty"`
	Description                        string `json:",omitempty"`
	Subject, Name, Kind, OwnerID, Role string
	Active                             bool
}

type RuntimeChoice struct {
	Host    string `json:",omitempty"`
	Runtime string `json:",omitempty"`
	Model   string `json:",omitempty"`
	Effort  string `json:",omitempty"`
}
type AgentPrompt struct {
	RuntimeChoice
	RuntimeVersion int64
	RuntimeReport  string
	Prompt         string
	PromptVersion  int64
}

// RuntimeObservation holds only option identifiers returned by the bound Agent.
// Probe observations cannot replace a confirmation from task execution.
type RuntimeObservation struct {
	Model, Effort   string
	Models, Efforts []string
	Confirmed       bool
	Probe           bool
	Reason          string
	ObservedAt      string
}
