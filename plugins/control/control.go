package control

import (
	"context"
	"strings"

	"github.com/lengzhao/pluginkit"
	"github.com/lengzhao/taskloom/cap/command"
	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/record"
	"github.com/lengzhao/taskloom/cap/task"
	"github.com/lengzhao/taskloom/runtime/taskcmd"
)

type timelineWriter interface {
	Append(context.Context, commit.Commit) error
}

// The six dependencies keep the cancellation fact, execution fence, phase
// and change events in the same task command and transaction.
type ControlDeps struct {
	Commits    timelineWriter     `json:"commits"`
	Commands   command.Handler    `json:"commands"`
	Tasks      task.Reader        `json:"tasks"`
	Flow       TaskFlow           `json:"flow"`
	Executions execution.Fencer   `json:"executions"`
	Events     record.EventWriter `json:"events"`
}
type ControlModule struct{ d ControlDeps }

func init() { pluginkit.Register("commands/flow", NewControl) }

func NewControl(_ struct{}, d ControlDeps) (*ControlModule, error) {
	if d.Commits == nil || d.Commands == nil || d.Tasks == nil || d.Flow == nil || d.Executions == nil || d.Events == nil {
		return nil, fault.ErrInput
	}
	return &ControlModule{d}, nil
}

func (m *ControlModule) Cancel(ctx context.Context, token, key string, in flow.Cancel) (flow.Ref, error) {
	return taskcmd.Run(ctx, m.d.Commands, token, key, "task.cancel", in.TaskID, in, func(tx context.Context, p identity.Principal) (flow.Ref, error) {
		reason := strings.TrimSpace(in.Reason)
		if reason == "" {
			return flow.Ref{}, fault.Input(fault.CodeRequired, "Reason")
		}
		if len(in.Reason) > 20000 {
			return flow.Ref{}, fault.Input(fault.CodeInvalid, "Reason")
		}
		t, _, e := taskcmd.Load(tx, m.d.Tasks, m.d.Flow, p, in.TaskID)
		if e != nil {
			return flow.Ref{}, e
		}
		if e = m.d.Executions.Fence(tx, t.Tenant, t.ID); e != nil {
			return flow.Ref{}, e
		}
		if _, e = m.d.Flow.Cancel(tx, t); e != nil {
			return flow.Ref{}, e
		}
		entry := commit.Commit{Tenant: t.Tenant, TaskID: t.ID, ID: taskcmd.ID(), Kind: "task.cancelled", Body: reason, Author: p.ID, OwnerID: p.OwnerID}
		if e = m.d.Commits.Append(tx, entry); e != nil {
			return flow.Ref{}, e
		}
		ref, err := taskcmd.Finish(tx, m.d.Flow, m.d.Events, t)
		ref.CommitID = entry.ID
		return ref, err
	})
}

// TaskFlow limits flow access to the operations used here.
type TaskFlow interface {
	flow.Reader
	flow.Refresher
	flow.Lifecycle
}
