package result

import (
	"context"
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
	"github.com/lengzhao/taskloom/cap/flowfacts"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/question"
	"github.com/lengzhao/taskloom/cap/record"
	"github.com/lengzhao/taskloom/cap/task"
	"github.com/lengzhao/taskloom/cap/taskwait"
	reviewrule "github.com/lengzhao/taskloom/domain/acceptance"
	"github.com/lengzhao/taskloom/domain/attachment"
	"github.com/lengzhao/taskloom/runtime/taskcmd"
)

type ReviewTasks interface {
	task.Reader
	SetReviewAgent(ctx context.Context, tenant, id, agent string) (task.Task, error)
}
type AgentDirectory interface {
	ListActiveMembers(context.Context, string, az.MemberQuery) ([]az.MemberOption, error)
}

// ResultDeps keeps delegation with verdicts because both lock the same
// current result and publish the same change. Members checks Agent ownership.
// Existing dependencies cover delivery and its effects: a result is a commit (commits) registered as
// the task's result (results) by a live execution the execution module
// pins (executions), and an approval, or the owner's own submission, closes
// the acting principal's open questions (questions), besides the command lifecycle, the task, its flow position and
// the change event. Questions is the question module's own write, so the
// approval and its closings stay one transaction without this module
// writing question records.
type ResultDeps struct {
	Waits      taskwait.Clearer   `json:"waits"`
	Commands   command.Handler    `json:"commands"`
	Members    AgentDirectory     `json:"members"`
	Tasks      ReviewTasks        `json:"tasks"`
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
	if d.Members == nil || d.Waits == nil || d.Commands == nil || d.Tasks == nil || d.Flow == nil || d.Executions == nil || d.Results == nil || d.Commits == nil || d.Events == nil || d.Questions == nil {
		return nil, fault.ErrInput
	}
	return &ResultModule{d}, nil
}

func (m *ResultModule) Submit(ctx context.Context, token, key string, in delivery.Submit) (flow.Ref, error) {
	return taskcmd.Run(ctx, m.d.Commands, token, key, "result.submit", in.TaskID, in, func(tx context.Context, p identity.Principal) (flow.Ref, error) {
		if in.ExecutionID == "" {
			return flow.Ref{}, fault.Input(fault.CodeRequired, "ExecutionID")
		}
		t, e := m.d.Tasks.GetTask(tx, p.Tenant, in.TaskID)
		if e != nil {
			return flow.Ref{}, e
		}
		facts, e := m.d.Flow.ReadFacts(tx, t, true)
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
		// The parent delivers only once its subtasks have ended.
		if e = m.d.Flow.CheckSubmit(tx, t); e != nil {
			return flow.Ref{}, e
		}
		// A retry after rejection needs a new commit, even for identical content.
		rejected := facts.Review != nil && facts.Review.Outcome == acceptance.OutcomeRejected
		if current := facts.Result; !rejected && current != nil && current.ExecutionID == v.ID &&
			attachment.Same(*facts.ResultCommit, in.Body, in.Files, in.Links) {
			return flow.Ref{TaskID: t.ID, ResultID: current.CommitID}, nil
		}
		c := commit.Commit{Tenant: t.Tenant, TaskID: t.ID, ID: taskcmd.ID(), Kind: delivery.KindResult, Body: in.Body, Files: in.Files, Links: in.Links, Author: p.ID, OwnerID: p.OwnerID}
		if e = m.d.Commits.Append(tx, c); e != nil {
			return flow.Ref{}, e
		}
		if e = m.d.Waits.ClearWait(tx, t.Tenant, t.ID); e != nil {
			return flow.Ref{}, e
		}
		if t.ReviewAgent != "" {
			t, e = m.d.Tasks.SetReviewAgent(tx, t.Tenant, t.ID, "")
			if e != nil {
				return flow.Ref{}, e
			}
		}
		if e = m.d.Results.RegisterResult(tx, delivery.Result{Tenant: t.Tenant, TaskID: t.ID, ExecutionID: v.ID, CommitID: c.ID}); e != nil {
			return flow.Ref{}, e
		}
		// The owner's own result needs no acceptance (see flow), so their
		// submission settles what they were asked, as approving would.
		if p.ID == t.Owner {
			if e = m.d.Questions.CloseAddressedTo(tx, p, t, question.ClosedOnOwnerSubmit); e != nil {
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
		t, e := m.d.Tasks.GetTask(tx, p.Tenant, in.TaskID)
		if e != nil {
			return flow.Ref{}, e
		}
		facts, e := m.d.Flow.ReadFacts(tx, t, true)
		if e != nil {
			return flow.Ref{}, e
		}
		if code := reviewrule.ReviewerBlock(p, t, facts.Position); code != "" {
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
		v := facts.Result
		if v == nil {
			return flow.Ref{}, fault.ErrNotFound
		}
		if v.CommitID != in.CommitID {
			return flow.Ref{}, fault.Conflict("result_changed")
		}
		if !reviewrule.Pending(facts.Position, facts.Review) {
			return flow.Ref{}, fault.Conflict(fault.CodeStepNotOpen)
		}
		// A verdict supersedes a review wait, including rejection and approval
		// with outstanding questions. Do not leave a dependency on the next round.
		if e = m.d.Waits.ClearWait(tx, t.Tenant, t.ID); e != nil {
			return flow.Ref{}, e
		}
		// The verdict is stored once, as an immutable commit referring to the result.
		c := commit.Commit{Tenant: t.Tenant, TaskID: t.ID, ID: taskcmd.ID(), Kind: acceptance.Kind(in.Outcome), Body: in.Reason, RefID: v.CommitID, Author: p.ID, OwnerID: p.OwnerID}
		if e = m.d.Commits.Append(tx, c); e != nil {
			return flow.Ref{}, e
		}
		// Approving settles whatever the reviewer was asked; questions to
		// others still hold completion.
		if in.Outcome == acceptance.OutcomeApproved {
			if e = m.d.Questions.CloseAddressedTo(tx, p, t, question.ClosedOnApproval); e != nil {
				return flow.Ref{}, e
			}
		}
		return taskcmd.Finish(tx, m.d.Flow, m.d.Events, t)
	})
}

// TaskFlow limits flow access to the operations used here.
type TaskFlow interface {
	ReadFacts(ctx context.Context, t task.Task, detail bool) (flowfacts.Snapshot, error)
	flow.Refresher
	flow.SubmitChecker
}

func (m *ResultModule) DelegateReview(ctx context.Context, token, key string, in acceptance.Delegation) (flow.Ref, error) {
	return taskcmd.Run(ctx, m.d.Commands, token, key, "review.delegate", in.TaskID, in, func(tx context.Context, p identity.Principal) (flow.Ref, error) {
		t, e := m.d.Tasks.GetTask(tx, p.Tenant, in.TaskID)
		if e != nil {
			return flow.Ref{}, e
		}
		if p.Kind != "human" || p.ID != t.Owner {
			return flow.Ref{}, az.ErrForbidden
		}
		facts, e := m.d.Flow.ReadFacts(tx, t, true)
		if e != nil {
			return flow.Ref{}, e
		}
		if facts.ResultCommit == nil || facts.ResultCommit.ID != in.CommitID {
			return flow.Ref{}, fault.Conflict("result_changed")
		}
		if t.ReviewAgent != "" || !reviewrule.Pending(facts.Position, facts.Review) {
			return flow.Ref{}, fault.Conflict(fault.CodeStepNotOpen)
		}
		if in.Agent == "" || in.Agent == facts.ResultCommit.Author {
			return flow.Ref{}, fault.Input(fault.CodeInvalid, "Agent")
		}
		people, e := m.d.Members.ListActiveMembers(tx, t.Tenant, az.MemberQuery{Subject: in.Agent, Kind: "agent"})
		if e != nil {
			return flow.Ref{}, e
		}
		if len(people) != 1 || people[0].Subject != in.Agent || people[0].Kind != "agent" || people[0].OwnerID != p.ID {
			return flow.Ref{}, fault.Input(fault.CodeInvalid, "Agent")
		}
		t, e = m.d.Tasks.SetReviewAgent(tx, t.Tenant, t.ID, in.Agent)
		if e != nil {
			return flow.Ref{}, e
		}
		c := commit.Commit{Tenant: t.Tenant, TaskID: t.ID, ID: taskcmd.ID(), Kind: "review.delegated", Author: p.ID, RefID: in.CommitID, Body: in.Agent}
		if e = m.d.Commits.Append(tx, c); e != nil {
			return flow.Ref{}, e
		}
		return taskcmd.Finish(tx, m.d.Flow, m.d.Events, t)
	})
}
