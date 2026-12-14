// Package flow defines a task's lifecycle. Only the phase and
// whether the task needs human acceptance are stored; the current step and
// what it waits on are derived from task facts on every read, so they can
// never drift from those facts.
package flow

import (
	"context"

	"github.com/lengzhao/taskloom/cap/task"
)

// Phase is the task-level lifecycle owned by the flow controller.
type Phase string

const (
	PhaseActive    Phase = "active"
	PhaseCancelled Phase = "cancelled"
	PhaseCompleted Phase = "completed"
)

// Step is derived from facts, never stored.
type Step string

const (
	// StepExecuting: no valid result yet.
	StepExecuting Step = "executing"
	// StepAccepting: a valid result waits for the owner's approval.
	StepAccepting Step = "accepting"
	// StepCompleted: the task is completed.
	StepCompleted Step = "completed"
)

// Acceptance is fixed per task at creation; deployment changes never alter it.
type Acceptance string

const (
	AcceptanceManual Acceptance = "manual"
	AcceptanceNone   Acceptance = "none"
)

// Position is a task's place in its lifecycle. Status and Acceptance
// are stored; State, Waiting and WaitingOnSubtasks are derived on read.
type Position struct {
	Status     Phase
	Tenant     string `json:"-"`
	TaskID     string
	Acceptance Acceptance
	State      Step
	Waiting    string
	// WaitingOnSubtasks: the active task cannot deliver because a direct required
	// subtask is active. It is a wait cause, not a step: work may still
	// be claimed, discussed and prepared; Waiting says why.
	WaitingOnSubtasks bool `json:",omitempty"`
}

type PositionStore interface {
	GetPosition(ctx context.Context, tenant, taskID string) (Position, error)
	CreatePosition(ctx context.Context, value Position) error
	// SavePosition replaces the stored position; writes are serialized by the
	// global write lock, so no compare-and-swap is needed.
	SavePosition(ctx context.Context, value Position) error
}

type Initializer interface {
	// Initialize creates the position with the given acceptance mode, fixed
	// from then on; empty takes the deployment default, an unknown mode is
	// fault.ErrInput.
	Initialize(ctx context.Context, value task.Task, acceptance Acceptance) (Position, error)
}

type Reader interface {
	// Read returns the stored position with its derived step.
	Read(ctx context.Context, value task.Task) (Position, error)
}

type Refresher interface {
	// Refresh completes the task once its facts satisfy completion.
	Refresh(ctx context.Context, value task.Task) (Position, error)
}

type OpenChecker interface {
	// CheckOpen allows assignment and claims on an active task.
	CheckOpen(ctx context.Context, value task.Task) (Position, error)
}

type SubmitChecker interface {
	// CheckSubmit allows a result once every direct subtask is
	// completed; otherwise it returns fault.ErrConflict.
	CheckSubmit(ctx context.Context, value task.Task) error
}

type Lifecycle interface {
	Cancel(ctx context.Context, value task.Task) (Position, error)
}

// Controller retains the full contract for existing implementations.
type Controller interface {
	Initializer
	Reader
	Refresher
	OpenChecker
	SubmitChecker
	Lifecycle
}
