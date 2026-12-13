package flow

import "context"

// Cancel ends an active task.
type Cancel struct{ TaskID string }

// Restart reopens a cancelled task in a new round, from the round the caller
// saw. Active and completed tasks reject it: active work is sent back by
// review, reassignment or a basis edit; a completed task is final and rework
// is a new task.
type Restart struct{ TaskID, RoundID string }

// Ref is what a task command fixed: the task, the round it left the task in
// and, when it opened one, the execution, or the result it submitted. Its
// receipt stores only this, so a replay returns the same Ref; callers read
// current facts through the task view.
//
// Command inputs carry only what each command must pin. Executions, results
// and commits already identify what a write applies to, so most commands need
// no client-side version; a fenced or superseded target is a conflict.
type Ref struct {
	TaskID, RoundID string
	CommitID        string `json:",omitempty"` // answer commit, when answering a question
	ResultID        string `json:",omitempty"`
	ExecutionID     string `json:",omitempty"`
}

// Commands cancels and restarts a task.
type Commands interface {
	Cancel(ctx context.Context, token, key string, in Cancel) (Ref, error)
	Restart(ctx context.Context, token, key string, in Restart) (Ref, error)
}
