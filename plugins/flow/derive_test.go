package flow_test

import (
	"context"
	"testing"

	"github.com/lengzhao/taskloom/cap/acceptance"
	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/delivery"
	capflow "github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/question"
	"github.com/lengzhao/taskloom/cap/task"
)

// facts lists what one derivation case writes before reading the position.
type facts struct {
	mode     capflow.Acceptance
	noGoal   bool   // stored before the goal was required at creation
	result   bool   // a current result on the task's basis
	verdict  string // "", acceptance.KindApproved or acceptance.KindRejected
	child    string // "", "required" or "cancelled": a direct subtask
	childOK  bool   // the subtask is completed
	question bool   // an unanswered question in the current round
	cancel   bool
}

// The step and what it waits on follow the documented order (docs/task-flow.md
// "推导什么"): rejection, cancellation and the priority of subtasks
// over open questions in Waiting.
func TestDerivationTable(t *testing.T) {
	for _, c := range []struct {
		name     string
		f        facts
		status   capflow.Phase
		step     capflow.Step
		waiting  string
		subtasks bool
	}{
		{"manual rejected waits for resubmission", facts{mode: capflow.AcceptanceManual, result: true, verdict: acceptance.KindRejected}, capflow.PhaseActive, capflow.StepAccepting, "验收未通过，等待重新提交", false},
		// Rejection is an earlier unmet condition, so pending subtasks and open questions do not replace it.
		{"split after rejection blocks resubmission", facts{mode: capflow.AcceptanceManual, result: true, verdict: acceptance.KindRejected, child: "required", question: true}, capflow.PhaseActive, capflow.StepAccepting, "等待子任务结束", true},
		{"manual approved with a required subtask pending", facts{mode: capflow.AcceptanceManual, result: true, verdict: acceptance.KindApproved, child: "required"}, capflow.PhaseActive, capflow.StepAccepting, "等待子任务结束", true},
		{"cancelled keeps the derived step", facts{mode: capflow.AcceptanceManual, cancel: true}, capflow.PhaseCancelled, capflow.StepExecuting, "任务已取消", false},
		{"cancelled without a goal", facts{mode: capflow.AcceptanceManual, noGoal: true, cancel: true}, capflow.PhaseCancelled, capflow.StepExecuting, "任务已取消", false},
		{"cancelled after rejection", facts{mode: capflow.AcceptanceManual, result: true, verdict: acceptance.KindRejected, cancel: true}, capflow.PhaseCancelled, capflow.StepAccepting, "任务已取消", false},
		{"cancelled hides subtasks and questions", facts{mode: capflow.AcceptanceManual, child: "required", question: true, cancel: true}, capflow.PhaseCancelled, capflow.StepExecuting, "任务已取消", false},
		// Executing waits for its result first; the subtask wait replaces that text.
		{"executing: required subtask before question", facts{mode: capflow.AcceptanceManual, child: "required", question: true}, capflow.PhaseActive, capflow.StepExecuting, "等待子任务结束", true},
		{"none with result: required subtask before question", facts{mode: capflow.AcceptanceNone, result: true, child: "required", question: true}, capflow.PhaseActive, capflow.StepExecuting, "等待子任务结束", true},
		{"approved: required subtask before question", facts{mode: capflow.AcceptanceManual, result: true, verdict: acceptance.KindApproved, child: "required", question: true}, capflow.PhaseActive, capflow.StepAccepting, "等待子任务结束", true},
		{"cancelled subtask does not wait", facts{mode: capflow.AcceptanceNone, result: true, child: "cancelled", question: true}, capflow.PhaseActive, capflow.StepExecuting, "等待被提问人回答问题", false},
		{"completed required subtask leaves the question", facts{mode: capflow.AcceptanceNone, result: true, child: "required", childOK: true, question: true}, capflow.PhaseActive, capflow.StepExecuting, "等待被提问人回答问题", false},
		// A task stored without a goal is not migrated: it derives from its other facts.
		{"no goal derives like any task", facts{mode: capflow.AcceptanceManual, noGoal: true, child: "required"}, capflow.PhaseActive, capflow.StepExecuting, "等待子任务结束", true},
		{"no goal completes on its facts", facts{mode: capflow.AcceptanceNone, noGoal: true, result: true}, capflow.PhaseCompleted, capflow.StepCompleted, "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := open(t)
			ctl := controller(t, s, c.f.mode)
			tk := task.Task{Tenant: "t", ID: "a", Owner: "u", Goal: "g"}
			if c.f.noGoal {
				tk.Goal = ""
			}
			e := s.Do(context.Background(), func(ctx context.Context) error {
				if e := s.CreateTask(ctx, tk); e != nil {
					return e
				}
				p, e := ctl.Initialize(ctx, tk, c.f.mode)
				if e != nil {
					return e
				}
				if c.f.result {
					if e = s.Append(ctx, commit.Commit{Tenant: "t", TaskID: "a", ID: "r1", Kind: "result", Body: "r", Author: "x"}); e != nil {
						return e
					}
					if e = s.RegisterResult(ctx, delivery.Result{Tenant: "t", TaskID: "a", CommitID: "r1"}); e != nil {
						return e
					}
				}
				if c.f.verdict != "" {
					if e = s.Append(ctx, commit.Commit{Tenant: "t", TaskID: "a", ID: "v1", Kind: c.f.verdict, Body: "why", RefID: "r1", Author: "u"}); e != nil {
						return e
					}
				}
				if c.f.child != "" {
					child := task.Task{Tenant: "t", ID: "b", ParentID: "a", Owner: "u", Goal: "g"}
					if e = s.CreateTask(ctx, child); e != nil {
						return e
					}
					cp, e := ctl.Initialize(ctx, child, capflow.AcceptanceNone)
					if e != nil {
						return e
					}
					if c.f.childOK || c.f.child == "cancelled" {
						cp.Status = capflow.PhaseCompleted
						if !c.f.childOK {
							cp.Status = capflow.PhaseCancelled
						}
						cp.State, cp.Waiting = "", ""
						if e = s.SavePosition(ctx, cp); e != nil {
							return e
						}
					}

				}
				if c.f.question {
					if e = s.Append(ctx, commit.Commit{Tenant: "t", TaskID: "a", ID: "qc", Kind: "question", Body: "?", Author: "x"}); e != nil {
						return e
					}
					if e = s.CreateQuestion(ctx, question.Question{Tenant: "t", TaskID: "a", ID: "q", CommitID: "qc", Addressee: "u"}); e != nil {
						return e
					}
				}
				if c.f.cancel {
					if _, e = ctl.Cancel(ctx, tk); e != nil {
						return e
					}
				}
				// Refresh never completes a task that still waits on something.
				p, e = ctl.Refresh(ctx, tk)
				expect(t, p, e, c.status, c.step, c.waiting)
				if p.WaitingOnSubtasks != c.subtasks {
					t.Fatalf("WaitingOnSubtasks %v, want %v", p.WaitingOnSubtasks, c.subtasks)
				}
				// Read derives the same position without writing.
				r, e := ctl.Read(ctx, tk)
				expect(t, r, e, c.status, c.step, c.waiting)
				return nil
			})
			if e != nil {
				t.Fatal(e)
			}
		})
	}
}
