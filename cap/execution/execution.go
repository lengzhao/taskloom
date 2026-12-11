package execution

import (
	"context"
	"time"

	"github.com/lengzhao/taskloom/cap/identity"
)

type Execution struct {
	Tenant, TaskID, ID, RoundID, Subject string
	// CredentialID binds an Agent execution to the credential that claimed it;
	// a different credential of the same Agent is a different instance.
	// CredentialID is empty exactly for human work, which binds no instance.
	CredentialID string
	BasisVersion int64
	// ProgressAt is when the executor last recorded progress (open, comment,
	// question or result). It is informational: nothing expires on it.
	ProgressAt time.Time
	// Writable is the only lifecycle fact Taskloom keeps: reassignment, a new
	// claim, return, reopen or cancel fence it at once. Whether an external
	// process still runs is unobservable here and is the Agent layer's concern.
	Writable bool
}
type Reader interface {
	Assignee(ctx context.Context, tenant, taskID string) (string, error)
	Current(ctx context.Context, tenant, taskID string) (Execution, error)
	GetExecution(ctx context.Context, tenant, id string) (Execution, error)
}
type Store interface {
	// AssignSubject records the handler and who made the assignment; the
	// assigner may later reassign (see the access rules).
	AssignSubject(ctx context.Context, tenant, taskID, subject, assigner string) error
	Reader
	OpenExecution(ctx context.Context, value Execution) (Execution, error)
	SaveExecution(ctx context.Context, value Execution) error
	// CredentialBound reports whether any execution of the task, current or
	// fenced, was bound to the credential: the only way Taskloom recognizes a
	// write from an old Agent instance.
	CredentialBound(ctx context.Context, tenant, taskID, credentialID string) (bool, error)
}

// The execution module is the only writer of execution records; other
// commands change them through the narrow interfaces below, inside their own
// transaction, so the rules of who holds an execution live in one place.

// Fencer revokes the write access of the task's current execution, as
// cancelling the task does; nothing else about it changes, and nothing waits
// for the executor to acknowledge.
type Fencer interface {
	Fence(ctx context.Context, tenant, taskID string) error
}

// Pinner is what result submission needs: the execution the caller named,
// required to be p's own and the task's current one, still writable on the
// task's current round and basis while the task is active. It stamps the
// caller's progress on it (a result is progress) and returns it.
type Pinner interface {
	Pin(ctx context.Context, p identity.Principal, tenant, taskID, executionID string) (Execution, error)
}

// Progress is called inside the transaction of a comment or question on the
// task. It stamps the caller's own writable execution with the time, and
// refuses with fault.ErrConflict a write from an Agent instance (credential)
// that executed the task but no longer holds a writable execution: a fenced
// execution may not comment or ask. People, and Agent instances that never
// executed the task, write as participants and are unaffected.
type Progress interface {
	RecordProgress(ctx context.Context, p identity.Principal, tenant, taskID string) error
}

// Assigner starts a handler's work inside the caller's command transaction.
// The caller has authenticated and authorized the actor and announces the
// change itself; Assigner writes no change event.
type Assigner interface {
	// AssignCreated assigns a task created in the same transaction, so
	// creating and assigning it is one atomic command. It checks the subject
	// is an active member, makes it a participant, fences the current
	// execution and, for a person, starts their manual work.
	AssignCreated(ctx context.Context, tenant, taskID, subject, assigner string) error
	// FollowBasis is called after the caller advanced the task's basis. A
	// person handling the task needs no claim, so their work restarts on the
	// new basis at once: the current execution is fenced and a new one opens
	// in the same round. An Agent's execution is left as it is, unable to
	// submit on the old basis, until the Agent claims again; nothing happens
	// when nobody handles the task or the person is no longer an active member.
	FollowBasis(ctx context.Context, tenant, taskID string) error
}

// Executor is what a task command needs from the caller's own execution of
// that task, inside the command's transaction.
type Executor interface {
	Progress
	// Hold returns p's own writable execution of the task on its current round
	// and basis while the task is active, or fault.ErrConflict.
	Hold(ctx context.Context, p identity.Principal, tenant, taskID string) (Execution, error)
	// Follow pins a held execution to the task's current basis and records
	// progress. It is called after the executor's own change to the task, such
	// as a required subtask it created, advanced the basis: the author of a
	// change already knows it, so its execution is not fenced by it.
	Follow(ctx context.Context, v Execution) error
}
