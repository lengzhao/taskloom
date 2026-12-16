// Package taskcmd holds the steps every task command shares: its command
// lifecycle, reading the task with its position, and deriving completion and
// announcing the change. Each takes only
// the narrow capabilities it uses, so no module carries another module's fields.
package taskcmd

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"

	capcommand "github.com/lengzhao/taskloom/cap/command"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/record"
	"github.com/lengzhao/taskloom/cap/task"
	"github.com/lengzhao/taskloom/runtime/command"
)

// ID returns a new random record ID.
func ID() string {
	var b [16]byte
	if _, e := rand.Read(b[:]); e != nil {
		panic("entropy unavailable")
	}
	return fmt.Sprintf("%x", b)
}

// Run wraps a task command in the shared lifecycle. The receipt stores only the
// Ref; current facts are read separately, so a replay never returns stale facts.
func Run[T any](ctx context.Context, h capcommand.Handler, token, key, operation, taskID string, in T, apply func(context.Context, identity.Principal) (flow.Ref, error)) (flow.Ref, error) {
	var out flow.Ref
	b, e := command.Run(ctx, h, capcommand.Request{Token: token, Key: key, Operation: operation, Resource: taskID}, in, func(tx context.Context, p identity.Principal) ([]byte, error) {
		ref, e := apply(tx, p)
		if e != nil {
			return nil, e
		}
		return json.Marshal(ref)
	})
	if e == nil {
		e = json.Unmarshal(b, &out)
	}
	return out, e
}

// Load reads the task and its position; commands pin their own targets.
func Load(ctx context.Context, tasks task.Reader, fl flow.Reader, p identity.Principal, taskID string) (task.Task, flow.Position, error) {
	t, e := tasks.GetTask(ctx, p.Tenant, taskID)
	if e != nil {
		return t, flow.Position{}, e
	}
	pos, e := fl.Read(ctx, t)
	return t, pos, e
}

// Finish lets the flow derive completion from the facts just written and
// announces the change, also to the direct parent whose view of its subtasks
// may change with it; the Ref carries the task ID.
func Finish(ctx context.Context, fl flow.Refresher, events record.EventWriter, t task.Task) (flow.Ref, error) {
	pos, e := fl.Refresh(ctx, t)
	if e != nil {
		return flow.Ref{}, e
	}
	for _, id := range []string{t.ID, t.ParentID} {
		if id == "" {
			continue
		}
		ev := record.Event{Tenant: t.Tenant, Resource: id, Kind: record.EventTaskChanged}
		// A child may be handled by the same Agent as its parent. This
		// unblock is new work on the parent, not a self-authored progress note.
		if id == t.ParentID && pos.Status != flow.PhaseActive {
			ev.Operation = "child.ended"
		}
		if e = events.AppendEvent(ctx, ev); e != nil {
			return flow.Ref{}, e
		}
	}
	return flow.Ref{TaskID: t.ID}, nil
}
