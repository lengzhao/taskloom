package execution

import (
	"context"
	"errors"
	"time"

	"github.com/lengzhao/pluginkit"
	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/command"
	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/record"
	"github.com/lengzhao/taskloom/cap/task"
	"github.com/lengzhao/taskloom/cap/taskwait"
	"github.com/lengzhao/taskloom/domain/attachment"
	"github.com/lengzhao/taskloom/domain/claim"
	"github.com/lengzhao/taskloom/runtime/taskcmd"
)

type CommentWriter interface {
	Append(context.Context, commit.Commit) error
}

// ExecutionDeps keeps ten dependencies together because the handover comment,
// wait release, fencing and new assignment must commit atomically.
// In addition to these writes, assignment resolves the subject
// (principals), checks it is an active member (members) and makes it a
// participant (participants), besides the command lifecycle, the task, its
// flow position, the execution records and the change event.
type ExecutionDeps struct {
	Commits      CommentWriter            `json:"commits"`
	Waits        taskwait.Clearer         `json:"waits"`
	Principals   identity.PrincipalReader `json:"principals"`
	Participants az.ParticipantWriter     `json:"participants"`
	Members      az.MemberReader          `json:"members"`
	Commands     command.Handler          `json:"commands"`
	Tasks        task.Reader              `json:"tasks"`
	Flow         TaskFlow                 `json:"flow"`
	Executions   execution.Store          `json:"executions"`
	Events       record.EventWriter       `json:"events"`
}
type ExecutionModule struct{ d ExecutionDeps }

func init() { pluginkit.Register("commands/execution", NewExecution) }

func NewExecution(_ struct{}, d ExecutionDeps) (*ExecutionModule, error) {
	if d.Commits == nil || d.Waits == nil || d.Commands == nil || d.Tasks == nil || d.Flow == nil || d.Executions == nil || d.Principals == nil || d.Members == nil || d.Participants == nil || d.Events == nil {
		return nil, fault.ErrInput
	}
	return &ExecutionModule{d}, nil
}

func (m *ExecutionModule) Open(ctx context.Context, token, key string, in execution.Open) (flow.Ref, error) {
	return taskcmd.Run(ctx, m.d.Commands, token, key, "execution.open", in.TaskID, in, func(tx context.Context, p identity.Principal) (flow.Ref, error) {
		t, e := m.d.Tasks.GetTask(tx, p.Tenant, in.TaskID)
		if e != nil {
			return flow.Ref{}, e
		}

		if !claim.HasCredential(p) {
			return flow.Ref{}, fault.Coded(az.ErrForbidden, fault.CodeCredentialRequired)
		}
		assigned, e := m.d.Executions.Assignee(tx, t.Tenant, t.ID)
		if e != nil {
			return flow.Ref{}, e
		}
		if assigned != p.ID {
			return flow.Ref{}, fault.Coded(az.ErrForbidden, fault.CodeNotAssigned)
		}
		if _, e = m.d.Flow.CheckOpen(tx, t); e != nil {
			return flow.Ref{}, e
		}
		// A new claim replaces any earlier one and fences it at once; only the
		// caller's own live claim on this task has nothing to replace.
		old, e := m.d.Executions.Current(tx, t.Tenant, t.ID)
		if e == nil {
			if claim.AlreadyOpen(p, old) {
				return flow.Ref{}, fault.Conflict(fault.CodeExecutionInProgress)
			}
			old.Writable = false
			if e = m.d.Executions.SaveExecution(tx, old); e != nil {
				return flow.Ref{}, e
			}
		} else if !errors.Is(e, fault.ErrNotFound) {
			return flow.Ref{}, e
		}
		v, e := m.start(tx, t, p.ID, claim.Credential(p))
		if e != nil {
			return flow.Ref{}, e
		}
		ref, e := taskcmd.Finish(tx, m.d.Flow, m.d.Events, t)
		ref.ExecutionID = v.ID
		return ref, e
	})
}

func (m *ExecutionModule) Assign(ctx context.Context, token, key string, in execution.Assignment) (flow.Ref, error) {
	return taskcmd.Run(ctx, m.d.Commands, token, key, "execution.assign", in.TaskID, in, func(tx context.Context, p identity.Principal) (flow.Ref, error) {
		t, pos, e := taskcmd.Load(tx, m.d.Tasks, m.d.Flow, p, in.TaskID)
		if e != nil {
			return flow.Ref{}, e
		}
		handover := in.Delegate || in.Message != ""
		if in.RequireAssigned || handover {
			current, err := m.d.Executions.Assignee(tx, t.Tenant, t.ID)
			if errors.Is(err, fault.ErrNotFound) || (err == nil && handover && current != p.ID) {
				return flow.Ref{}, fault.Conflict(fault.CodeVersionChanged)
			} else if err != nil {
				return flow.Ref{}, err
			}
		}
		if handover && p.Kind != "human" {
			return flow.Ref{}, az.ErrForbidden
		}
		var commentID string
		if in.Message != "" {
			if err := attachment.Check(in.Message, nil, nil); err != nil {
				return flow.Ref{}, err
			}
			commentID = taskcmd.ID()
			c := commit.Commit{Tenant: t.Tenant, TaskID: t.ID, ID: commentID, Author: p.ID, Kind: "comment", Body: in.Message}
			if err := m.d.Commits.Append(tx, c); err != nil {
				return flow.Ref{}, err
			}
		}
		started, e := m.assign(tx, t, pos, in, p.ID)
		if e != nil {
			return flow.Ref{}, e
		}
		ref, e := taskcmd.Finish(tx, m.d.Flow, m.d.Events, t)
		ref.ExecutionID, ref.CommitID = started.ID, commentID
		return ref, e
	})
}

// AssignUnassigned runs inside the caller’s write transaction, including the precondition.
func (m *ExecutionModule) AssignUnassigned(ctx context.Context, tenant, taskID, subject, assigner string) error {
	t, e := m.d.Tasks.GetTask(ctx, tenant, taskID)
	if e != nil {
		return e
	}
	pos, e := m.d.Flow.Read(ctx, t)
	if e != nil {
		return e
	}
	if _, err := m.d.Executions.Assignee(ctx, tenant, taskID); err == nil {
		return fault.Conflict(fault.CodeVersionChanged)
	} else if !errors.Is(err, fault.ErrNotFound) {
		return err
	}
	_, e = m.assign(ctx, t, pos, execution.Assignment{Subject: subject}, assigner)
	return e
}

// assign makes subject the task's handler: an active member who becomes a
// participant, fencing the current execution. A person needs no separate
// claim, so their manual work starts here; an Agent still claims, binding
// the execution to one credential.
func (m *ExecutionModule) assign(tx context.Context, t task.Task, pos flow.Position, in execution.Assignment, assigner string) (execution.Execution, error) {
	subject := in.Subject
	if pos.Status != flow.PhaseActive {
		return execution.Execution{}, fault.Conflict(fault.CodeTaskNotActive)
	}
	if _, e := m.d.Flow.CheckOpen(tx, t); e != nil {
		return execution.Execution{}, e
	}
	who, e := m.d.Principals.Resolve(tx, t.Tenant, subject)
	if e != nil {
		return execution.Execution{}, e
	}
	if in.Delegate {
		if pos.State != flow.StepExecuting {
			return execution.Execution{}, fault.Conflict(fault.CodeVersionChanged)
		}
		if who.Kind != "agent" || who.OwnerID != assigner {
			return execution.Execution{}, az.ErrForbidden
		}
	}
	if who.Kind != "agent" && who.Kind != "human" {
		return execution.Execution{}, fault.Input(fault.CodeInvalid, "Subject")
	}
	member, e := m.d.Members.GetMember(tx, t.Tenant, who.ID)
	if e != nil || !member.Active {
		return execution.Execution{}, fault.Coded(az.ErrForbidden, "member_inactive", "Subject")
	}
	if e = m.Fence(tx, t.Tenant, t.ID); e != nil {
		return execution.Execution{}, e
	}
	// The owner already holds every task right; a participation row would add nothing.
	if subject != t.Owner {
		if e = m.d.Participants.SetParticipant(tx, az.Participant{Tenant: t.Tenant, TaskID: t.ID, Subject: subject}, true); e != nil {
			return execution.Execution{}, e
		}
	}
	if e = m.d.Waits.ClearWait(tx, t.Tenant, t.ID); e != nil {
		return execution.Execution{}, e
	}
	if e = m.d.Executions.AssignSubject(tx, t.Tenant, t.ID, subject, assigner); e != nil {
		return execution.Execution{}, e
	}
	if who.Kind == "human" {
		return m.start(tx, t, who.ID, "")
	}
	return execution.Execution{}, nil
}

// start opens a writable execution for this task. Agent work
// is bound to the credential that claimed it; human work passes no credential.
func (m *ExecutionModule) start(ctx context.Context, t task.Task, subject, credential string) (execution.Execution, error) {
	v := execution.Execution{Tenant: t.Tenant, TaskID: t.ID, ID: taskcmd.ID(), Subject: subject, CredentialID: credential, Writable: true, ProgressAt: time.Now()}
	return m.d.Executions.OpenExecution(ctx, v)
}

// Fence implements execution.Fencer.
func (m *ExecutionModule) Fence(ctx context.Context, tenant, taskID string) error {
	v, e := m.d.Executions.Current(ctx, tenant, taskID)
	if errors.Is(e, fault.ErrNotFound) {
		return nil
	}
	if e != nil || !v.Writable {
		return e
	}
	v.Writable = false
	return m.d.Executions.SaveExecution(ctx, v)
}

// Pin implements execution.Pinner.
func (m *ExecutionModule) Pin(ctx context.Context, p identity.Principal, tenant, taskID, executionID string) (execution.Execution, error) {
	v, e := m.d.Executions.GetExecution(ctx, tenant, executionID)
	if e != nil {
		return v, e
	}
	if v.TaskID != taskID || !claim.Owns(p, v) {
		return v, fault.Coded(az.ErrForbidden, fault.CodeNotYourExecution)
	}
	latest, e := m.d.Executions.Current(ctx, tenant, taskID)
	if e != nil {
		return v, e
	}
	if latest.ID != v.ID {
		return v, fault.Conflict(fault.CodeExecutionFenced)
	}
	t, e := m.d.Tasks.GetTask(ctx, tenant, taskID)
	if e != nil {
		return v, e
	}
	pos, e := m.d.Flow.Read(ctx, t)
	if e != nil {
		return v, e
	}
	if code := claim.SubmitBlock(p, pos, v); code != "" {
		return v, fault.Conflict(code)
	}
	v.ProgressAt = time.Now()
	return v, m.d.Executions.SaveExecution(ctx, v)
}

// Hold implements execution.Executor.
func (m *ExecutionModule) Hold(ctx context.Context, p identity.Principal, tenant, taskID string) (execution.Execution, error) {
	t, e := m.d.Tasks.GetTask(ctx, tenant, taskID)
	if e != nil {
		return execution.Execution{}, e
	}
	pos, e := m.d.Flow.Read(ctx, t)
	if e != nil {
		return execution.Execution{}, e
	}
	v, e := m.d.Executions.Current(ctx, tenant, taskID)
	if errors.Is(e, fault.ErrNotFound) {
		return execution.Execution{}, fault.Conflict(fault.CodeExecutionFenced)
	}
	if e != nil {
		return execution.Execution{}, e
	}
	if code := claim.SubmitBlock(p, pos, v); code != "" {
		return execution.Execution{}, fault.Conflict(code)
	}
	return v, nil
}

// RecordProgress implements execution.Progress. Callers invoke it inside their
// own command transaction; it never changes the flow or emits a task change.
func (m *ExecutionModule) RecordProgress(ctx context.Context, p identity.Principal, tenant, taskID string) error {
	v, e := m.d.Executions.Current(ctx, tenant, taskID)
	if errors.Is(e, fault.ErrNotFound) {
		return nil
	}
	if e != nil {
		return e
	}
	if v.Writable && claim.Owns(p, v) {
		v.ProgressAt = time.Now()
		return m.d.Executions.SaveExecution(ctx, v)
	}
	// Only the current execution can be writable, so a credential bound to any
	// execution of this task is now fenced. A person is not an instance: their
	// comment is their own whatever happened to their manual work.
	credential := claim.Credential(p)
	if credential == "" {
		return nil
	}
	bound, e := m.d.Executions.CredentialBound(ctx, tenant, taskID, credential)
	if e != nil {
		return e
	}
	if bound {
		return fault.Conflict(fault.CodeExecutionFenced)
	}
	return nil
}

// TaskFlow limits flow access to the operations used here.
type TaskFlow interface {
	flow.Reader
	flow.Refresher
	flow.OpenChecker
}
