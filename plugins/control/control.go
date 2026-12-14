package control

import (
	"context"

	"github.com/lengzhao/pluginkit"
	"github.com/lengzhao/taskloom/cap/command"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/record"
	"github.com/lengzhao/taskloom/cap/task"
	"github.com/lengzhao/taskloom/runtime/taskcmd"
)

type ControlDeps struct {
	Commands   command.Handler    `json:"commands"`
	Tasks      task.Reader        `json:"tasks"`
	Flow       TaskFlow           `json:"flow"`
	Executions execution.Fencer   `json:"executions"`
	Events     record.EventWriter `json:"events"`
}
type ControlModule struct{ d ControlDeps }

func init() { pluginkit.Register("commands/flow", NewControl) }

func NewControl(_ struct{}, d ControlDeps) (*ControlModule, error) {
	if d.Commands == nil || d.Tasks == nil || d.Flow == nil || d.Executions == nil || d.Events == nil {
		return nil, fault.ErrInput
	}
	return &ControlModule{d}, nil
}

func (m *ControlModule) Cancel(ctx context.Context, token, key string, in flow.Cancel) (flow.Ref, error) {
	return taskcmd.Run(ctx, m.d.Commands, token, key, "task.cancel", in.TaskID, in, func(tx context.Context, p identity.Principal) (flow.Ref, error) {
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
		return taskcmd.Finish(tx, m.d.Flow, m.d.Events, t)
	})
}

// Restart reopens a cancelled task in a new round from the round the caller
// saw; flow rejects active and completed tasks. Cancelling already fenced the
// execution and a cancelled task takes no assignment or claim, so nothing is
// left to fence here.
func (m *ControlModule) Restart(ctx context.Context, token, key string, in flow.Restart) (flow.Ref, error) {
	return taskcmd.Run(ctx, m.d.Commands, token, key, "task.restart", in.TaskID, in, func(tx context.Context, p identity.Principal) (flow.Ref, error) {
		t, pos, e := taskcmd.Load(tx, m.d.Tasks, m.d.Flow, p, in.TaskID)
		if e != nil {
			return flow.Ref{}, e
		}
		if pos.RoundID != in.RoundID {
			return flow.Ref{}, fault.Conflict(fault.CodeRoundChanged)
		}
		if _, e = m.d.Flow.Restart(tx, t); e != nil {
			return flow.Ref{}, e
		}
		return taskcmd.Finish(tx, m.d.Flow, m.d.Events, t)
	})
}

// TaskFlow limits flow access to the operations used here.
type TaskFlow interface {
	flow.Reader
	flow.Completion
	flow.Lifecycle
}
