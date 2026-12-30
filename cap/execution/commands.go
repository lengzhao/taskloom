package execution

import (
	"context"

	"github.com/lengzhao/taskloom/cap/flow"
)

// Assignment names who handles a task.
type Assignment struct {
	TaskID, Subject string
	Message         string `json:",omitempty"` // optional handover comment from the current human handler
	Delegate        bool   `json:",omitempty"` // require an active Agent in this tenant
	RequireAssigned bool   `json:",omitempty"`
}

// Open claims the assigned task.
type Open struct {
	TaskID string
}

// Commands assigns a task and opens an execution of it.
type Commands interface {
	Assign(ctx context.Context, token, key string, in Assignment) (flow.Ref, error)
	Open(ctx context.Context, token, key string, in Open) (flow.Ref, error)
}
