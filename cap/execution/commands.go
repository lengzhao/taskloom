package execution

import (
	"context"

	"github.com/lengzhao/taskloom/cap/flow"
)

// Assignment names who handles a task.
type Assignment struct{ TaskID, Subject string }

// Open pins the basis the caller read, so work never starts on unseen criteria.
type Open struct {
	TaskID       string
	BasisVersion int64
}

// Commands assigns a task and opens an execution of it.
type Commands interface {
	Assign(ctx context.Context, token, key string, in Assignment) (flow.Ref, error)
	Open(ctx context.Context, token, key string, in Open) (flow.Ref, error)
}
