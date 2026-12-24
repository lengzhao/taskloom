package task

import (
	"context"
	"errors"
	"strings"

	az "github.com/lengzhao/taskloom/cap/authorization"
	cmd "github.com/lengzhao/taskloom/cap/command"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/identity"
	api "github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/cap/taskwait"
	reviewrule "github.com/lengzhao/taskloom/domain/acceptance"
	"github.com/lengzhao/taskloom/runtime/command"
)

func (s *Service) Wait(ctx context.Context, token, key string, in api.WaitEdit) error {
	req := cmd.Request{Token: token, Key: key, Resource: in.TaskID, Operation: "task.wait"}
	if in.ResultID != "" {
		req.Operation = "task.wait.review"
	}
	if in.Clear {
		req.Operation += ".clear"
	}
	_, err := command.Run(ctx, s.d.Commands, req, in, func(tx context.Context, p identity.Principal) ([]byte, error) {
		t, e := s.d.Tasks.GetTask(tx, p.Tenant, in.TaskID)
		if e != nil {
			return nil, e
		}
		if in.ResultID != "" {
			facts, err := s.d.Flow.ReadFacts(tx, t, true)
			if err != nil {
				return nil, err
			}
			if reviewrule.ReviewerBlock(p, t, facts.Position) != "" || !reviewrule.Pending(facts.Position, facts.Review) || facts.Result == nil {
				return nil, fault.Conflict(fault.CodeStepNotOpen)
			}
			if facts.Result.CommitID != in.ResultID {
				return nil, fault.Conflict("result_changed")
			}
		} else {
			pos, e := s.d.Flow.Read(tx, t)
			if e != nil {
				return nil, e
			}
			if pos.Status != flow.PhaseActive || pos.State != flow.StepExecuting {
				return nil, fault.Conflict(fault.CodeStepNotOpen)
			}
			handler, e := s.d.Waits.Assignee(tx, p.Tenant, t.ID)
			if errors.Is(e, fault.ErrNotFound) {
				return nil, fault.Conflict(fault.CodeStepNotOpen)
			}
			if e != nil {
				return nil, e
			}
			if handler == "" {
				return nil, az.ErrForbidden
			}
			if p.Kind == "agent" && !in.Clear {
				if _, e = s.d.Executor.Hold(tx, p, p.Tenant, t.ID); e != nil {
					return nil, e
				}
			}
		}
		prev, e := s.d.Waits.WaitState(tx, p.Tenant, t.ID)
		if e != nil {
			return nil, e
		}
		if in.ExpectedVersion == nil {
			return nil, fault.Input(fault.CodeRequired, "ExpectedVersion")
		}
		if prev.WaitVersion != *in.ExpectedVersion {
			return nil, fault.Conflict(fault.CodeVersionChanged)
		}
		reason := strings.TrimSpace(in.Reason)
		kind := "wait.set"
		if in.Message != "" {
			if !in.Clear || len(in.Message) > 4000 || strings.TrimSpace(in.Message) == "" {
				return nil, fault.Input(fault.CodeInvalid, "Message")
			}
			if e = s.d.Authorization.Check(tx, p, "commit.append", t.ID); e != nil {
				return nil, e
			}
			if _, e = s.append(tx, p, t, "comment", in.Message, ""); e != nil {
				return nil, e
			}
		}
		if in.Clear {
			if reason != "" || len(in.Tasks) > 0 {
				return nil, fault.Input(fault.CodeInvalid, "Clear")
			}
			if prev.Wait == nil {
				return nil, fault.Conflict(fault.CodeStepNotOpen)
			}
			kind, reason = "wait.cleared", "解除等待"
		} else {
			if len(reason) > 2000 {
				return nil, fault.Input(fault.CodeInvalid, "Reason")
			}
			if e = s.checkWait(tx, p, t.ID, in.Tasks); e != nil {
				return nil, e
			}
			if reason == "" {
				reason = "等待依赖任务结束"
			}
		}
		entry, e := s.append(tx, p, t, kind, reason, "")
		if e != nil {
			return nil, e
		}
		if in.Clear {
			e = s.d.Waits.ClearWait(tx, p.Tenant, t.ID)
		} else {
			e = s.d.Waits.ReplaceWait(tx, p.Tenant, t.ID, taskwait.Wait{CommitID: entry.ID, Tasks: in.Tasks, Reason: reason, CreatedBy: p.ID, CreatedAt: entry.CreatedAt})
		}
		if e != nil {
			return nil, e
		}
		return []byte("{}"), s.event(tx, t)
	})
	return err
}

// Traverse both explicit waits and the active children that block submission.
// Only direct IDs are authorized and returned to the editor. A hidden path
// produces the same conflict as any other cycle.
func (s *Service) checkWait(ctx context.Context, p identity.Principal, source string, ids []string) error {
	invalid := fault.Input(fault.CodeInvalid, "Tasks")
	if len(ids) == 0 {
		return fault.Input(fault.CodeRequired, "Tasks")
	}
	if len(ids) > 100 {
		return invalid
	}
	unique := map[string]bool{}
	for _, id := range ids {
		if id == "" || unique[id] || id == source {
			return invalid
		}
		unique[id] = true
		if err := s.d.Authorization.Check(ctx, p, "task.read", id); err != nil {
			return err
		}
	}
	pending := append([]string(nil), ids...)
	seen := map[string]bool{}
	anyActive := false
	for len(pending) > 0 {
		// Bound each frontier query and visit shared descendants once.
		n := min(len(pending), 400)
		batch := make([]string, 0, n)
		for _, id := range pending[:n] {
			if id == source {
				return fault.Conflict("wait_cycle")
			}
			if !seen[id] {
				seen[id] = true
				batch = append(batch, id)
			}
		}
		pending = pending[n:]
		if len(batch) == 0 {
			continue
		}
		phases, err := s.d.Waits.WaitPhases(ctx, p.Tenant, batch)
		if err != nil {
			return err
		}
		active := batch[:0]
		for _, id := range batch {
			if phases[id] == flow.PhaseActive {
				active = append(active, id)
			} else if unique[id] && phases[id] != flow.PhaseCompleted {
				return fault.Conflict("wait_target_ended")
			}
		}
		if len(active) == 0 {
			continue
		}
		anyActive = true
		waits, err := s.d.Waits.WaitTargets(ctx, p.Tenant, active)
		if err != nil {
			return err
		}
		children, err := s.d.Waits.WaitChildren(ctx, p.Tenant, active)
		if err != nil {
			return err
		}
		for _, id := range active {
			pending = append(pending, waits[id]...)
		}
		pending = append(pending, children...)
	}
	if !anyActive {
		return fault.Conflict("wait_target_ended")
	}
	return nil
}
