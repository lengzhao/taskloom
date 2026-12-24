package taskview

import (
	"context"
	"errors"
	"slices"

	"github.com/lengzhao/taskloom/cap/acceptance"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/notify"
	"github.com/lengzhao/taskloom/cap/record"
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
		if out.Review == nil && reviewrule.Pending(pos, out.Review) && out.ResultCommit != nil {
			c := out.ResultCommit
			out.Review = &acceptance.Review{CommitID: c.ID, Reviewer: t.Owner, Outcome: acceptance.OutcomePending}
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
	out.State, e = s.d.Tasks.WaitState(ctx, t.Tenant, t.ID)
	if e != nil {
		return out, e
	}
	if out.Wait != nil {
		out.Position.Waiting = "等待：" + out.Wait.Reason
	}
	out.NextActor = nextActor(out)
	return out, nil
}

// WaitingAssignee is the wait text of an active task nobody handles yet.
const WaitingAssignee = "等待负责人分配处理人"

// actorIDs is shared by inbox, reminder scans and change replay.
func actorIDs(t task.Task, v taskview.Snapshot) []string {
	switch v.NextActor {
	case taskview.ActorOwner:
		return []string{t.Owner}
	case taskview.ActorReviewer:
		if v.Review != nil {
			return []string{v.Review.Reviewer}
		}
	case taskview.ActorAssignee:
		return []string{v.Assignee}
	case taskview.ActorAddressee:
		ids := make([]string, 0, len(v.Questions))
		for _, q := range v.Questions {
			ids = append(ids, q.Addressee)
		}
		return ids
	}
	return nil
}

func waitsOn(p identity.Principal, t task.Task, v taskview.Snapshot) bool {
	return slices.Contains(actorIDs(t, v), p.ID)
}

// Each *Block returns the first reason an action is unavailable, or "" when the
// matching Can* flag is true, so flags and explanations cannot drift apart.
func reviewBlock(p identity.Principal, t task.Task, out taskview.Snapshot) string {
	if out.ResultCommit == nil || !reviewrule.Pending(out.Position, out.Review) {
		return fault.CodeStepNotOpen
	}
	return reviewrule.ReviewerBlock(p, t, out.Position)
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
	case out.Wait != nil:
		return ""
	case pos.WaitingOnSubtasks:
		// The next move is on the subtasks, which reach their own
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

func (s *Query) filterWait(ctx context.Context, p identity.Principal, v *taskview.Snapshot) error {
	if v.Wait == nil {
		return nil
	}
	ids := []string{}
	for _, id := range v.Wait.Tasks {
		ok, e := s.allowed(ctx, p, "task.read", id)
		if e != nil {
			return e
		}
		if ok {
			ids = append(ids, id)
		} else {
			v.Wait.Hidden++
		}
	}
	v.Wait.Tasks = ids
	return nil
}

func (s *Query) forMe(ctx context.Context, p identity.Principal, t task.Task, v taskview.Snapshot) (bool, error) {
	if !waitsOn(p, t, v) {
		return false, nil
	}
	if p.Kind != "agent" || p.OwnerID == "" {
		return true, nil
	}
	return s.allowed(ctx, p, "task.wake", t.ID)
}

// ChangeAction re-evaluates current eligibility even for replayed events.
// Self-authored progress never starts another turn.
func (s *Query) ChangeAction(ctx context.Context, p identity.Principal, event record.Event) (string, error) {
	t, e := s.d.Tasks.GetTask(ctx, p.Tenant, event.Resource)
	if e != nil {
		return "", e
	}
	v, e := s.readFacts(ctx, t, false)
	if e != nil {
		return "", e
	}
	if event.Kind == record.EventAgentReminder || event.Kind == record.EventOwnerReminder {
		if event.Superseded || p.Kind != "agent" {
			return "", nil
		}
		if event.Kind == record.EventOwnerReminder {
			if v.NextActor != taskview.ActorAssignee || t.Owner != p.ID || v.Assignee == p.ID {
				return "", nil
			}
		} else if !waitsOn(p, t, v) {
			return "", nil
		}
		if ok, err := s.allowed(ctx, p, "task.wake", t.ID); !ok {
			return "", err
		}
		return "ready", nil
	}
	if v.Position.Status != flow.PhaseActive {
		return "stop", nil
	}
	if p.Kind == "agent" && p.OwnerID != "" && (v.Assignee == p.ID || waitsOn(p, t, v)) {
		ok, err := s.allowed(ctx, p, "task.wake", t.ID)
		if err != nil {
			return "", err
		}
		if !ok {
			return "stop", nil
		}
	}
	if v.Wait != nil && v.Assignee == p.ID && v.NextActor == "" {
		if event.Subject == p.ID {
			return "", nil
		}
		return "update", nil
	}
	if event.Subject == p.ID && event.Operation != "task.wait" && event.Operation != "task.wait.clear" && event.Operation != "task.wait.review.clear" && event.Operation != "task.create" {
		return "", nil
	}
	// A direct instruction from the Agent's human owner can require a
	// response even while children block submission. Keep inbox and flow
	// unchanged. Explicit waits and the wake authorization above still win.
	if p.Kind == "agent" && p.OwnerID != "" && event.Subject == p.OwnerID &&
		v.Assignee == p.ID && event.Operation == "commit.append" &&
		v.Position.WaitingOnSubtasks && v.Wait == nil {
		return "ready", nil
	}
	if waitsOn(p, t, v) {
		return "ready", nil
	}
	if event.Operation == "execution.assign" && v.Assignee != p.ID {
		return "stop", nil
	}
	if event.Subject != p.ID && v.Assignee == p.ID {
		return "update", nil
	}
	return "", nil
}

// One task event reaches all eligible actors. An unavailable addressee
// must not prevent another Agent from answering their own question.
func (s *Query) ReminderTargets(ctx context.Context, tenant, id string) (notify.ReminderTargets, error) {
	var out notify.ReminderTargets
	t, err := s.d.Tasks.GetTask(ctx, tenant, id)
	if errors.Is(err, fault.ErrNotFound) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	v, err := s.readFacts(ctx, t, false)
	if err != nil {
		return out, err
	}
	seen := map[string]bool{}
	for _, subject := range actorIDs(t, v) {
		if seen[subject] {
			continue
		}
		seen[subject] = true
		p, err := s.d.Tasks.Resolve(ctx, tenant, subject)
		if err != nil {
			return out, err
		}
		if p.Kind != "agent" {
			continue
		}
		ok, err := s.allowed(ctx, p, "task.wake", id)
		if err != nil {
			return out, err
		}
		if !ok {
			out.Retry = true
			continue
		}
		return notify.ReminderTargets{Agent: true, Owner: v.NextActor == taskview.ActorAssignee && t.Owner != p.ID}, nil
	}
	return out, nil
}
