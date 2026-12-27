package acceptance

import (
	"context"

	"github.com/lengzhao/taskloom/cap/flow"
)

// Decision is the reviewer's verdict on the task's current result.
type Decision struct {
	TaskID string
	Verdict
}

// Commands records a verdict.
type Commands interface {
	Review(ctx context.Context, token, key string, in Decision) (flow.Ref, error)
}

type Delegation struct{ TaskID, CommitID, Agent string }
type Delegator interface {
	DelegateReview(ctx context.Context, token, key string, in Delegation) (flow.Ref, error)
}
