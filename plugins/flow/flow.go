// Package flow implements the task lifecycle as a function of task facts.
// It stores only phase and the acceptance mode fixed at creation; the
// step and what it waits on are recomputed from the current
// result, its review, open questions and subtasks every time they
// are read.
package flow

import (
	"context"
	"errors"
	"fmt"

	"github.com/lengzhao/pluginkit"
	"github.com/lengzhao/taskloom/cap/acceptance"
	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/delivery"
	"github.com/lengzhao/taskloom/cap/fault"
	capflow "github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/flowfacts"
	"github.com/lengzhao/taskloom/cap/plan"
	"github.com/lengzhao/taskloom/cap/question"
	"github.com/lengzhao/taskloom/cap/record"
	"github.com/lengzhao/taskloom/cap/task"
	"github.com/lengzhao/taskloom/cap/taskwait"
	reviewrule "github.com/lengzhao/taskloom/domain/acceptance"
)

type Config struct {
	// Acceptance is the mode new tasks are created with: manual (default) or none.
	Acceptance capflow.Acceptance `json:"acceptance"`
}

func (c *Config) SetDefaults() {
	if c.Acceptance == "" {
		c.Acceptance = capflow.AcceptanceManual
	}
}
func (c *Config) Validate() error {
	if !knownAcceptance(c.Acceptance) {
		return fmt.Errorf("unknown acceptance %q", c.Acceptance)
	}
	return nil
}

// Deps are the facts completion depends on, plus the stored position.
// Eight fields, reviewed: Plan is one more real input to the same completion
// rule; a separate plugin would only move that rule, and the submit check reuses it.
// WaitTransitions releases reverse edges synchronously on a terminal write.
// Events stays explicit so wait releases use the same journal as other commands.
// There is no background observer or second owner of phase transitions.
type WaitTransitions interface {
	taskwait.Clearer
	DependentPage(context.Context, string, string, string, int) ([]string, error)
	WaitTargets(context.Context, string, []string) (map[string][]string, error)
	WaitPhases(context.Context, string, []string) (map[string]capflow.Phase, error)
	ClearActiveWaits(context.Context, string, []string) error
}
type Deps struct {
	Events    record.EventWriter    `json:"events"`
	Waits     WaitTransitions       `json:"waits"`
	Positions capflow.PositionStore `json:"positions"`
	Results   delivery.Reader       `json:"results"`
	// Commits reads the result commit, including its author.
	Commits   commit.Lookup     `json:"commits"`
	Reviews   acceptance.Reader `json:"reviews"`
	Questions question.Reader   `json:"questions"`
	// Plan reads the direct subtasks a delivery waits for.
	Plan plan.Reader `json:"plan"`
}
type Controller struct {
	c Config
	d Deps
}

func init() { pluginkit.Register("task/flow", New) }

func New(c Config, d Deps) (*Controller, error) {
	c.SetDefaults()
	if err := c.Validate(); err != nil {
		return nil, err
	}
	if d.Events == nil || d.Waits == nil || d.Positions == nil || d.Results == nil || d.Commits == nil || d.Reviews == nil || d.Questions == nil || d.Plan == nil {
		return nil, errors.New("flow requires events, waits, positions, results, commits, reviews, questions and plan")
	}
	return &Controller{c, d}, nil
}

func knownAcceptance(a capflow.Acceptance) bool {
	return a == capflow.AcceptanceManual || a == capflow.AcceptanceNone
}

func (c *Controller) Initialize(ctx context.Context, t task.Task, acceptance capflow.Acceptance) (capflow.Position, error) {
	if acceptance == "" {
		acceptance = c.c.Acceptance
	}
	if !knownAcceptance(acceptance) {
		return capflow.Position{}, fault.Input(fault.CodeInvalid, "Acceptance")
	}
	p := capflow.Position{Status: capflow.PhaseActive, Tenant: t.Tenant, TaskID: t.ID, Acceptance: acceptance}
	if e := c.d.Positions.CreatePosition(ctx, p); e != nil {
		return p, e
	}
	p, _, e := c.derive(ctx, t, p, &evaluation{})
	return p, e
}

// load reads the stored position. Rows written before the acceptance mode was
// recorded are rejected rather than guessed.
func (c *Controller) load(ctx context.Context, t task.Task) (capflow.Position, error) {
	p, e := c.d.Positions.GetPosition(ctx, t.Tenant, t.ID)
	if e != nil {
		return p, e
	}
	if !knownAcceptance(p.Acceptance) {
		return p, fault.ErrConflict
	}
	p.State, p.Waiting, p.WaitingOnSubtasks = "", "", false
	return p, nil
}

// waitingChildren is the waiting text while a direct subtask is active; children are not refreshed, each is complete only by its own rule.
const waitingChildren = "等待子任务结束"

// derive fills State and Waiting from facts. done reports that an active task
// satisfies completion: a valid result, the owner's
// approval when acceptance is manual and someone other than the owner
// submitted, no open question and every direct subtask
// completed.
func (c *Controller) derive(ctx context.Context, t task.Task, p capflow.Position, facts *evaluation) (capflow.Position, bool, error) {
	if p.Status == capflow.PhaseCompleted {
		p.State = capflow.StepCompleted
		if facts.detail {
			if err := c.loadResult(ctx, t, p, facts); err != nil {
				return p, false, err
			}
		}
		return p, false, nil
	}
	if err := c.loadResult(ctx, t, p, facts); err != nil {
		return p, false, err
	}
	state, waiting := result(t, p, facts.Snapshot)
	p.State, p.Waiting = state, waiting
	rejected := facts.Review != nil && facts.Review.Outcome == acceptance.OutcomeRejected
	if p.Status == capflow.PhaseActive && (state == capflow.StepExecuting || waiting == "" || rejected) {
		pending, e := c.childrenPending(ctx, t)
		if e != nil {
			return p, false, e
		}
		if pending {
			p.Waiting, p.WaitingOnSubtasks = waitingChildren, true
		}
	}
	if p.Waiting == "" || (facts.view && p.Status == capflow.PhaseActive) {
		open, e := c.d.Questions.OpenQuestions(ctx, t.Tenant, t.ID)
		if e != nil {
			return p, false, e
		}
		facts.Questions = open
		if p.Waiting == "" && len(open) > 0 {
			p.Waiting = "等待被提问人回答问题"
		}
	}
	if p.Status == capflow.PhaseCancelled {
		p.Waiting = "任务已取消"
		return p, false, nil
	}
	return p, p.Waiting == "", nil
}

type evaluation struct {
	flowfacts.Snapshot
	view, detail bool
}

// ReadFacts shares a single evaluation with the task view. Summary rows skip
// completed deliveries and reviews that do not affect the current step.
func (c *Controller) ReadFacts(ctx context.Context, t task.Task, detail bool) (flowfacts.Snapshot, error) {
	p, err := c.load(ctx, t)
	if err != nil {
		return flowfacts.Snapshot{}, err
	}
	facts := evaluation{view: true, detail: detail}
	facts.Position, _, err = c.derive(ctx, t, p, &facts)
	return facts.Snapshot, err
}

func (c *Controller) loadResult(ctx context.Context, t task.Task, p capflow.Position, facts *evaluation) error {
	v, err := c.d.Results.CurrentResult(ctx, t.Tenant, t.ID)
	if errors.Is(err, fault.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	facts.Result = &v
	result, err := c.d.Commits.Get(ctx, t.Tenant, t.ID, v.CommitID)
	if err != nil {
		return err
	}
	facts.ResultCommit = &result
	if !facts.detail && p.Acceptance == capflow.AcceptanceNone {
		return nil
	}
	r, err := c.d.Reviews.LatestReview(ctx, t.Tenant, t.ID, v.CommitID)
	if errors.Is(err, fault.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	// An approval by a previous owner remains in history, but the new
	// owner must accept an unfinished task. A rejection still requires resubmission.
	if p.Status == capflow.PhaseActive && r.Outcome == acceptance.OutcomeApproved && r.Reviewer != t.Reviewer() {
		return nil
	}
	facts.Review = &r
	return nil
}

// result derives the step from the current result and its review.
func result(t task.Task, p capflow.Position, facts flowfacts.Snapshot) (capflow.Step, string) {
	result := facts.ResultCommit
	if result == nil {
		return capflow.StepExecuting, "等待提交结果"
	}

	// A rejected result stays rejected even if its author later becomes owner.
	if facts.Review != nil && facts.Review.Outcome == acceptance.OutcomeRejected {
		return capflow.StepAccepting, "验收未通过，等待重新提交"
	}
	// The owner accepts others' work; a result the owner submitted as handler
	// needs no acceptance from themselves, whatever the acceptance mode.
	if p.Acceptance == capflow.AcceptanceNone || result.Author == t.Owner {
		return capflow.StepExecuting, ""
	}
	r := facts.Review
	if r == nil {
		if t.ReviewAgent != "" {
			return capflow.StepAccepting, "等待 Agent 验收"
		}
		return capflow.StepAccepting, "等待负责人验收"
	}

	if r.Outcome != acceptance.OutcomeApproved || r.Reviewer != t.Reviewer() {
		return capflow.StepAccepting, "等待负责人验收"
	}
	return capflow.StepAccepting, ""
}

// childrenPending reports whether a direct subtask is active.
// A cancelled subtask no longer blocks submission.
func (c *Controller) childrenPending(ctx context.Context, t task.Task) (bool, error) {
	links, e := c.d.Plan.Children(ctx, t.Tenant, t.ID)
	if e != nil {
		return false, e
	}
	for _, l := range links {

		child, e := c.d.Positions.GetPosition(ctx, l.Tenant, l.ChildID)
		if e != nil {
			return false, e
		}
		if child.Status == capflow.PhaseActive {
			return true, nil
		}
	}
	return false, nil
}

// CheckSubmit allows a result only once every direct subtask has ended.
func (c *Controller) CheckSubmit(ctx context.Context, t task.Task) error {
	pending, e := c.childrenPending(ctx, t)
	if e != nil {
		return e
	}
	if pending {
		return fault.Conflict("required_children_pending")
	}
	return nil
}

func (c *Controller) Read(ctx context.Context, t task.Task) (capflow.Position, error) {
	p, e := c.load(ctx, t)
	if e != nil {
		return p, e
	}
	p, _, e = c.derive(ctx, t, p, &evaluation{})
	return p, e
}

func (c *Controller) Refresh(ctx context.Context, t task.Task) (capflow.Position, error) {
	p, e := c.load(ctx, t)
	if e != nil {
		return p, e
	}
	p, done, e := c.derive(ctx, t, p, &evaluation{})
	if e != nil || !done {
		return p, e
	}
	p.Status = capflow.PhaseCompleted
	if p, e = c.save(ctx, p); e != nil {
		return p, e
	}
	return c.Read(ctx, t)
}

// save writes the stored fields of p.
func (c *Controller) save(ctx context.Context, p capflow.Position) (capflow.Position, error) {
	stored := p
	stored.State, stored.Waiting, stored.WaitingOnSubtasks = "", "", false
	if err := c.d.Positions.SavePosition(ctx, stored); err != nil {
		return p, err
	}
	if p.Status == capflow.PhaseActive {
		return p, nil
	}
	return p, c.releaseWaits(ctx, p)
}

func (c *Controller) CheckOpen(ctx context.Context, t task.Task) (capflow.Position, error) {
	p, e := c.Read(ctx, t)
	if e != nil {
		return p, e
	}
	if p.Status != capflow.PhaseActive {
		return p, fault.Conflict(fault.CodeTaskNotActive)
	}
	return p, nil
}

func (c *Controller) Cancel(ctx context.Context, t task.Task) (capflow.Position, error) {
	p, e := c.load(ctx, t)
	if e != nil {
		return p, e
	}
	if p.Status != capflow.PhaseActive {
		return p, fault.Conflict(fault.CodeTaskNotActive)
	}
	p.Status = capflow.PhaseCancelled
	if _, e = c.save(ctx, p); e != nil {
		return p, e
	}
	return c.Read(ctx, t)
}

// CheckSplit runs inside creation's write transaction. A submitted result
// freezes the tree even when open questions delay completion.
func (c *Controller) CheckSplit(ctx context.Context, t task.Task) error {
	p, err := c.load(ctx, t)
	if err != nil {
		return err
	}
	if p.Status != capflow.PhaseActive {
		return fault.Conflict(fault.CodeTaskNotActive)
	}
	facts := evaluation{detail: true}
	if err = c.loadResult(ctx, t, p, &facts); err != nil {
		return err
	}
	if code := reviewrule.SplitBlock(p, facts.Result, facts.Review); code != "" {
		return fault.Conflict(code)
	}
	return nil
}

// releaseWaits runs inside the terminal command. A cancellation calls for a
// decision immediately, completion only once the last prerequisite has ended.
func (c *Controller) releaseWaits(ctx context.Context, p capflow.Position) error {
	w := c.d.Waits
	if err := w.ClearWait(ctx, p.Tenant, p.TaskID); err != nil {
		return err
	}
	const size = 200
	after := ""
	for {
		ids, err := w.DependentPage(ctx, p.Tenant, p.TaskID, after, size)
		if err != nil || len(ids) == 0 {
			return err
		}
		after = ids[len(ids)-1]
		ready := ids
		if p.Status == capflow.PhaseCompleted {
			ready, err = c.readyWaits(ctx, p.Tenant, ids)
			if err != nil {
				return err
			}
		}
		if err := w.ClearActiveWaits(ctx, p.Tenant, ready); err != nil {
			return err
		}
		for _, id := range ready {
			if err := c.d.Events.AppendEvent(ctx, record.Event{Tenant: p.Tenant, Resource: id, Kind: record.EventTaskChanged, Operation: "wait.released"}); err != nil {
				return err
			}
		}
		if len(ids) < size {
			return nil
		}
	}
}

// Resolve shared prerequisites once per page without retaining the entire graph.
func (c *Controller) readyWaits(ctx context.Context, tenant string, ids []string) ([]string, error) {
	targets, err := c.d.Waits.WaitTargets(ctx, tenant, ids)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var deps []string
	for _, id := range ids {
		if len(targets[id]) == 0 {
			return nil, errors.New("dangling wait edge")
		}
		for _, dep := range targets[id] {
			if !seen[dep] {
				seen[dep] = true
				deps = append(deps, dep)
			}
		}
	}
	phases, err := c.d.Waits.WaitPhases(ctx, tenant, deps)
	if err != nil {
		return nil, err
	}
	var ready []string
	for _, id := range ids {
		done := true
		for _, dep := range targets[id] {
			if phases[dep] != capflow.PhaseCompleted {
				done = false
				break
			}
		}
		if done {
			ready = append(ready, id)
		}
	}
	return ready, nil
}
