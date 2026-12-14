package taskview

import (
	"context"
	"errors"

	"github.com/lengzhao/taskloom/cap/acceptance"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/task"
	"github.com/lengzhao/taskloom/cap/taskview"
	reviewrule "github.com/lengzhao/taskloom/domain/acceptance"
)

func (s *Query) ReadFacts(ctx context.Context, t task.Task) (taskview.Snapshot, error) {
	return s.readFacts(ctx, t, true)
}

// List rows use the same actor rules but need neither execution details
// nor question bodies. A result is still needed for the unassigned wait.
func (s *Query) readFacts(ctx context.Context, t task.Task, detail bool) (taskview.Snapshot, error) {
	facts, e := s.d.Flow.ReadFacts(ctx, t, detail)
	pos := facts.Position
	if e != nil {
		return taskview.Snapshot{}, e
	}
	out := taskview.Snapshot{Position: pos}
	assigned, assignedErr := s.d.Executions.Assignee(ctx, t.Tenant, t.ID)
	if assignedErr == nil {
		out.Assignee = assigned
	} else if !errors.Is(assignedErr, fault.ErrNotFound) {
		return out, assignedErr
	}
	if detail {
		ex, e := s.d.Executions.Current(ctx, t.Tenant, t.ID)
		if e == nil {
			out.Execution = &ex
		} else if !errors.Is(e, fault.ErrNotFound) {
			return out, e
		}
	}
	out.Result = facts.Result
	if detail || pos.State == flow.StepAccepting {
		out.ResultCommit = facts.ResultCommit
		out.Review = facts.Review
		if out.Review == nil && pos.State == flow.StepAccepting && out.ResultCommit != nil {
			c := out.ResultCommit
			out.Review = &acceptance.Review{CommitID: c.ID, Reviewer: t.Owner, Outcome: acceptance.OutcomePending, BasisVersion: c.BasisVersion}
		}
	}
	if pos.Status == flow.PhaseActive {
		for _, q := range facts.Questions {
			if !detail {
				out.Questions = append(out.Questions, taskview.OpenQuestion{Question: q})
				continue
			}
			c, e := s.d.Commits.Get(ctx, t.Tenant, t.ID, q.CommitID)
			if e != nil {
				return out, e
			}
			out.Questions = append(out.Questions, taskview.OpenQuestion{Question: q, Asker: c.Author, Body: c.Body, Options: c.Options, Recommended: c.Recommended, AskedAt: c.CreatedAt})
		}
	}
	// Nobody can deliver before someone handles the task: say what is
	// actually awaited. The flow derives its text from results alone.
	if pos.Status == flow.PhaseActive && pos.State == flow.StepExecuting && out.Assignee == "" && out.Result == nil && !pos.WaitingOnSubtasks {
		out.Position.Waiting = WaitingAssignee
	}
	out.NextActor = nextActor(out)
	return out, nil
}

// WaitingAssignee is the wait text of an active task nobody handles yet.
const WaitingAssignee = "等待负责人分配处理人"

func waitsOn(p identity.Principal, t task.Task, v taskview.Snapshot) bool {
	switch v.NextActor {
	case taskview.ActorOwner:
		return p.Kind == "human" && p.ID == t.Owner
	case taskview.ActorReviewer:
		return p.Kind == "human" && v.Review != nil && p.ID == v.Review.Reviewer
	case taskview.ActorAssignee:
		return v.Assignee == p.ID
	case taskview.ActorAddressee:
		for _, q := range v.Questions {
			if q.Addressee == p.ID {
				return true
			}
		}
	}
	return false
}

// Each *Block returns the first reason an action is unavailable, or "" when the
// matching Can* flag is true, so flags and explanations cannot drift apart.
func reviewBlock(p identity.Principal, t task.Task, out taskview.Snapshot) string {
	if out.Review == nil || out.ResultCommit == nil {
		return fault.CodeStepNotOpen
	}
	if code := reviewrule.ReviewerBlock(p, t, out.Position); code != "" {
		return code
	}
	return reviewrule.BasisBlock(t, out.ResultCommit.BasisVersion)
}

// nextActor is viewer independent and derived only from facts already read.
func nextActor(out taskview.Snapshot) taskview.Actor {
	pos := out.Position
	switch {
	case pos.Status != flow.PhaseActive:
		return ""
	case len(out.Questions) > 0:
		// Whoever was asked must answer before the task can complete.
		return taskview.ActorAddressee
	case pos.WaitingOnSubtasks:
		// The next move is on the required subtasks, which reach their own
		// actors; nobody on this task is waited on until they complete.
		return ""
	case pos.State == flow.StepAccepting && out.Review != nil && out.Review.Outcome == acceptance.OutcomePending:
		return taskview.ActorReviewer
	case pos.Waiting == "":
		return ""
	case out.Assignee == "":
		return taskview.ActorOwner
	}
	return taskview.ActorAssignee
}
