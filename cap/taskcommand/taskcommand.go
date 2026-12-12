// Package taskcommand holds the named commands on a task's own facts:
// creating it, editing its basis, commenting, its participants, project,
// tags, and handing it over to another owner.
package taskcommand

import (
	"context"

	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/flow"
)

// Create may place the new task under ParentID in the same transaction; the
// creator then needs planning rights on the parent, or, for an Agent, the
// parent's current execution. Required says whether the parent's delivery
// waits for it. Owner, only for a subtask, names any active human member;
// empty means the creator, or the parent's owner when an Agent creates it.
// Acceptance fixes the task's acceptance mode; empty is the deployment
// default for a person and none for an Agent's subtask. Assignee assigns the
// new task in the same transaction, as the assign command would; a person
// needs assignment rights on the new task, an Agent is limited by the
// deployment's agent assignment policy.
type Create struct {
	Title, Goal, Criteria, ProjectID, ParentID string
	Owner                                      string          `json:",omitempty"`
	Required                                   bool            `json:",omitempty"`
	Acceptance                                 flow.Acceptance `json:",omitempty"`
	Assignee                                   string          `json:",omitempty"`
	// Tags are active tag IDs from the tenant's vocabulary, at most
	// catalog.MaxTaskTags; any creator, person or Agent, may choose them.
	Tags []string `json:",omitempty"`
}

// TagChange adds and removes tags on a task. It merges into the current set
// and pins no version, so concurrent changes do not overwrite each other.
type TagChange struct {
	TaskID      string
	Add, Remove []string
}

// Handover makes Owner, an active person, responsible for the task. It pins
// SeenOwner, the owner the caller saw, so two handovers cannot both apply.
type Handover struct {
	TaskID, Owner, SeenOwner, Reason string
}

// KindOwnerChanged is the timeline commit of a handover; its body is the
// JSON of OwnerChange.
const KindOwnerChanged = "task.owner"

type OwnerChange struct {
	From, To, Reason string
}

// Ownership hands a task over to another responsible person.
type Ownership interface {
	Handover(ctx context.Context, credential, idempotencyKey string, value Handover) (Ref, error)
}

// Edit changes the basis and pins the basis version the editor saw.
type Edit struct {
	TaskID, Goal, Criteria string
	BasisVersion           int64
}

// Rename changes only the title, which is outside the basis; SeenTitle is the
// title the caller saw, so a concurrent rename is refused, not overwritten.
type Rename struct {
	TaskID, Title, SeenTitle string
}

// Comment may carry files of the same task and links; Body may then be empty.
type Comment struct {
	TaskID, Body, RefID string
	Files               []string      `json:",omitempty"`
	Links               []commit.Link `json:",omitempty"`
}

// Ref is what a task command fixed: the task and, for a comment, the commit it
// appended. Its receipt stores only this, so a replay returns the same Ref;
// callers read current facts through the task view.
type Ref struct {
	TaskID   string
	CommitID string `json:",omitempty"`
}
type Participation struct {
	TaskID, Subject string
	Present         bool
}
type Commands interface {
	SetParticipant(ctx context.Context, credential, idempotencyKey string, value Participation) error
	Create(ctx context.Context, credential, idempotencyKey string, value Create) (Ref, error)
	Edit(ctx context.Context, credential, idempotencyKey string, value Edit) (Ref, error)
	// Rename needs the same rights as Edit and leaves the basis version alone.
	Rename(ctx context.Context, credential, idempotencyKey string, value Rename) (Ref, error)
	Comment(ctx context.Context, credential, idempotencyKey string, value Comment) (Ref, error)
	// SetTags is for the task's owner or an administrator.
	SetTags(ctx context.Context, credential, idempotencyKey string, value TagChange) error
}
