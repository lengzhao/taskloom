// Package taskwait describes a handler's explicit, replaceable wait.
package taskwait

import (
	"context"
	"time"
)

type Wait struct {
	CommitID          string `json:",omitempty"` // wait.set commit, absent on legacy waits
	Reason, CreatedBy string
	CreatedAt         time.Time
	Tasks             []string
	Hidden            int `json:",omitempty"`
}
type State struct {
	Wait        *Wait `json:",omitempty"`
	WaitVersion int64
}
type Reader interface {
	WaitState(context.Context, string, string) (State, error)
}
type Clearer interface {
	ClearWait(context.Context, string, string) error
}
type Store interface {
	Reader
	Clearer
	ReplaceWait(context.Context, string, string, Wait) error
	Dependents(context.Context, string, string) ([]string, error)
}
