package result

import (
	"context"
	"errors"
	"strings"

	"github.com/lengzhao/pluginkit"
	"github.com/lengzhao/taskloom/cap/acceptance"
	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/command"
	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/delivery"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/question"
	"github.com/lengzhao/taskloom/cap/record"
	"github.com/lengzhao/taskloom/cap/task"
	reviewrule "github.com/lengzhao/taskloom/domain/acceptance"
	"github.com/lengzhao/taskloom/domain/attachment"
	"github.com/lengzhao/taskloom/runtime/taskcmd"
)

// ResultDeps has eight fields: a result is a commit (commits) registered as
// the round's result (results) by a live execution the execution module
// pins (executions), and an approval, or the owner's own submission, closes
// the owner's open questions (questions), besides the command lifecycle, the task, its flow position and
// the change event. Questions is the question module's own write, so the
// approval and its closings stay one transaction without this module
// writing question records.
type ResultDeps struct {
	Commands   command.Handler    `json:"commands"`
	Tasks      task.Reader        `json:"tasks"`
	Flow       TaskFlow           `json:"flow"`
	Executions execution.Pinner   `json:"executions"`
	Results    delivery.Store     `json:"results"`
	Commits    commit.Log         `json:"commits"`
	Events     record.EventWriter `json:"events"`
	Questions  question.Closer    `json:"questions"`
}
type ResultModule struct{ d ResultDeps }

func init() { pluginkit.Register("commands/result", NewResults) }

func NewResults(_ struct{}, d ResultDeps) (*ResultModule, error) {
	if d.Commands == nil || d.Tasks == nil || d.Flow == nil || d.Executions == nil || d.Results == nil || d.Commits == nil || d.Events == nil || d.Questions == nil {
		return nil, fault.ErrInput
	}
	return &ResultModule{d}, nil
}

func (m *ResultModule) Submit(ctx context.Context, token, key string, in delivery.Submit) (flow.Ref, error) {
	return taskcmd.Run(ctx, m.d.Commands, token, key, "result.submit", in.TaskID, in, func(tx context.Context, p identity.Principal) (flow.Ref, error) {
		if in.ExecutionID == "" {
			return flow.Ref{}, fault.Input(fault.CodeRequired, "ExecutionID")
		}
		t, pos, e := taskcmd.Load(tx, m.d.Tasks, m.d.Flow, p, in.TaskID)
		if e != nil {
			return flow.Ref{}, e
		}
		v, e := m.d.Executions.Pin(tx, p, t.Tenant, t.ID, in.ExecutionID)
		if e != nil {
			return flow.Ref{}, e
		}
		// Nothing to deliver is invalid input, not a state conflict.
		if e = attachment.Check(in.Body, in.Files, in.Links); e != nil {
			return flow.Ref{}, e
		}
		// The parent delivers only once its required subtasks are completed.
		if e = m.d.Flow.CheckSubmit(tx, t); e != nil {
			return flow.Ref{}, e
		}
		current, currentErr := m.d.Results.CurrentResult(tx, t.Tenant, t.ID, v.RoundID)
		if currentErr == nil && current.ExecutionID == v.ID {
			old, e := m.d.Commits.Get(tx, t.Tenant, t.ID, current.CommitID)
			if e != nil {
				return flow.Ref{}, e
			}
			if old.BasisVersion == t.BasisVersion && attachment.Same(old, in.Body, in.Files, in.Links) {
				return flow.Ref{TaskID: t.ID, RoundID: pos.RoundID, ResultID: current.CommitID}, nil
			}
		} else if currentErr != nil && !errors.Is(currentErr, fault.ErrNotFound) {
			return flow.Ref{}, currentErr
		}
		c := commit.Commit{Tenant: t.Tenant, TaskID: t.ID, ID: taskcmd.ID(), Kind: delivery.KindResult, Body: in.Body, Files: in.Files, Links: in.Links, Author: p.ID, OwnerID: p.OwnerID, BasisVersion: t.BasisVersion}
		if e = m.d.Commits.Append(tx, c); e != nil {
			return flow.Ref{}, e
		}
		if e = m.d.Results.RegisterResult(tx, delivery.Result{Tenant: t.Tenant, TaskID: t.ID, RoundID: v.RoundID, ExecutionID: v.ID, CommitID: c.ID}); e != nil {
			return flow.Ref{}, e
		}
		// The owner's own result needs no acceptance (see flow), so their
		// submission settles what they were asked, as approving would.
		if p.ID == t.Owner {
			if e = m.d.Questions.CloseAddressedTo(tx, p, t, v.RoundID, question.ClosedOnOwnerSubmit); e != nil {
				return flow.Ref{}, e
			}
		}
		ref, err := taskcmd.Finish(tx, m.d.Flow, m.d.Events, t)
		ref.ResultID = c.ID
		return ref, err
	})
}

func (m *ResultModule) Review(ctx context.Context, token, key string, in acceptance.Decision) (flow.Ref, error) {
	return taskcmd.Run(ctx, m.d.Commands, token, key, "result.review", in.TaskID, in, func(tx context.Context, p identity.Principal) (flow.Ref, error) {
		t, pos, e := taskcmd.Load(tx, m.d.Tasks, m.d.Flow, p, in.TaskID)
		if e != nil {
			return flow.Ref{}, e
		}
		if code := reviewrule.ReviewerBlock(p, t, pos); code != "" {
			if code == fault.CodeNotReviewer {
				return flow.Ref{}, fault.Coded(az.ErrForbidden, code)
			}
			return flow.Ref{}, fault.Conflict(code)
		}
		if in.Outcome != acceptance.OutcomeApproved && in.Outcome != acceptance.OutcomeRejected {
			return flow.Ref{}, fault.Input(fault.CodeInvalid, "Outcome")
		}
		if len(in.Reason) > 20000 {
			return flow.Ref{}, fault.Input(fault.CodeInvalid, "Reason")
		}
		// A rejection returns work to the executor, which needs to know what to change.
		if in.Outcome == acceptance.OutcomeRejected && strings.TrimSpace(in.Reason) == "" {
			return flow.Ref{}, fault.Input(fault.CodeRequired, "Reason")
		}
		v, e := m.d.Results.CurrentResult(tx, t.Tenant, t.ID, pos.RoundID)
		if e != nil {
			return flow.Ref{}, e
		}
		if v.CommitID != in.CommitID {
			return flow.Ref{}, fault.Conflict("result_changed")
		}
		result, e := m.d.Commits.Get(tx, t.Tenant, t.ID, v.CommitID)
		if e != nil {
			return flow.Ref{}, e
		}
		if code := reviewrule.BasisBlock(t, result.BasisVersion); code != "" {
			return flow.Ref{}, fault.Conflict(code)
		}
		// The verdict is stored once, as an immutable commit referring to the result.
		c := commit.Commit{Tenant: t.Tenant, TaskID: t.ID, ID: taskcmd.ID(), Kind: acceptance.Kind(in.Outcome), Body: in.Reason, RefID: v.CommitID, Author: p.ID, BasisVersion: t.BasisVersion}
		if e = m.d.Commits.Append(tx, c); e != nil {
			return flow.Ref{}, e
		}
		// Approving settles whatever the owner was asked; questions to
		// others still hold completion.
		if in.Outcome == acceptance.OutcomeApproved {
			if e = m.d.Questions.CloseAddressedTo(tx, p, t, pos.RoundID, question.ClosedOnApproval); e != nil {
				return flow.Ref{}, e
			}
		}
		return taskcmd.Finish(tx, m.d.Flow, m.d.Events, t)
	})
}

// TaskFlow limits flow access to the operations used here.
type TaskFlow interface {
	flow.Reader
	flow.Completion
	flow.SubmitChecker
}
