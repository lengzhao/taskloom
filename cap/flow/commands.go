package flow

import "context"

// Cancel ends an active task.
type Cancel struct {
	TaskID string
	Reason string `json:",omitempty"`
}

// Ref is what a task command fixed: the task
// and, when it opened one, the execution, or the result it submitted. Its
// receipt stores only this, so a replay returns the same Ref; callers read
// current facts through the task view.
//
// Command inputs carry only what each command must pin. Executions, results
// and commits already identify what a write applies to, so most commands need
// no client-side version; a fenced or superseded target is a conflict.
type Ref struct {
	TaskID      string
	CommitID    string `json:",omitempty"` // answer, assignment or cancellation
	ResultID    string `json:",omitempty"`
	ExecutionID string `json:",omitempty"`
}

// Commands cancels a task.
type Commands interface {
	Cancel(ctx context.Context, token, key string, in Cancel) (Ref, error)
}
