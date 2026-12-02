package delivery

import (
	"context"

	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/flow"
)

// KindResult is the commit kind of a submitted result; its commit ID is the
// stable result reference.
const KindResult = "result"

// Submit delivers text, files of the same task and links; any one suffices.
type Submit struct {
	TaskID, ExecutionID, Body string
	Files                     []string      `json:",omitempty"`
	Links                     []commit.Link `json:",omitempty"`
}

// Commands submits the caller's result.
type Commands interface {
	Submit(ctx context.Context, token, key string, in Submit) (flow.Ref, error)
}
