package taskview

import (
	"context"
	"errors"

	"github.com/lengzhao/pluginkit"
	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/flowfacts"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/plan"
	"github.com/lengzhao/taskloom/cap/task"
	"github.com/lengzhao/taskloom/cap/taskview"
	"github.com/lengzhao/taskloom/cap/taskwait"
	"github.com/lengzhao/taskloom/cap/unitofwork"
	reviewrule "github.com/lengzhao/taskloom/domain/acceptance"
	"github.com/lengzhao/taskloom/domain/claim"
)

// TaskSource narrows inbox reads to possible actors; it grants no access.
type TaskSource interface {
	taskwait.Reader
	identity.PrincipalReader
	task.Lister
	InboxCandidates(ctx context.Context, tenant, subject, after string, limit int) ([]task.Task, error)
}

// TimelineSource adds a grouped read to the existing timeline dependency.
type TimelineSource interface {
	commit.Reader
	AfterTask(ctx context.Context, tenant, taskID string, position int64, limit int) ([]commit.Commit, error)
	RejectedResults(ctx context.Context, tenant string, ids []string) (map[string]int, error)
}

// AssignmentReader joins the current assignee and assigning actor within
// the same read transaction, using the existing execution store.
type AssignmentReader interface {
	execution.Reader
	CredentialBound(ctx context.Context, tenant, taskID, credentialID string) (bool, error)
	AssignedBy(ctx context.Context, tenant, taskID string) (string, error)
}

// InitialPolicy shares the creator policy with the command without exposing writes.
type InitialPolicy interface {
	InitialScope(context.Context, identity.Principal, task.Task) (string, error)
}

type QueryDeps struct {
	Initial       InitialPolicy          `json:"initial"`
	Commits       TimelineSource         `json:"commits"`
	Transactions  unitofwork.Viewer      `json:"transactions"`
	Tasks         TaskSource             `json:"tasks"`
	Flow          TaskFlow               `json:"flow"`
	Executions    AssignmentReader       `json:"executions"`
	Identity      identity.Authenticator `json:"identity"`
	Authorization az.Authorizer          `json:"authorization"`
	// Plan shows the direct parent and subtasks, filtered by what the viewer may read.
	Plan         plan.Reader          `json:"plan"`
	Participants az.ParticipantLister `json:"participants"`
}
type Query struct{ d QueryDeps }

func init() {
	pluginkit.Register("query/task", func(_ struct{}, d QueryDeps) (*Query, error) { return NewQuery(d) })
}

// NewQuery builds the read-only task view aggregation.
func NewQuery(d QueryDeps) (*Query, error) {
	if d.Initial == nil || d.Commits == nil || d.Transactions == nil || d.Tasks == nil || d.Flow == nil || d.Executions == nil || d.Identity == nil || d.Authorization == nil || d.Plan == nil || d.Participants == nil {
		return nil, fault.ErrInput
	}
	return &Query{d}, nil
}

func (s *Query) Read(ctx context.Context, token, taskID string, filter taskview.TimelineFilter) (taskview.View, error) {
	return s.read(ctx, taskID, filter, func(tx context.Context) (identity.Principal, error) {
		return s.d.Identity.Authenticate(tx, token)
	})
}

// ReadForNotification resolves only the current owner inside the read transaction.
// It never issues credentials or accepts a caller-selected viewer.
func (s *Query) ReadForNotification(ctx context.Context, tenant, taskID string) (taskview.View, error) {
	return s.read(ctx, taskID, taskview.TimelineFilter{Limit: 1}, func(tx context.Context) (identity.Principal, error) {
		t, err := s.d.Tasks.GetTask(tx, tenant, taskID)
		if err != nil {
			return identity.Principal{}, err
		}
		return s.d.Tasks.Resolve(tx, tenant, t.Owner)
	})
}

func (s *Query) read(ctx context.Context, taskID string, filter taskview.TimelineFilter, viewer func(context.Context) (identity.Principal, error)) (taskview.View, error) {
	var view taskview.View
	if filter.AfterTask != nil && (*filter.AfterTask < 0 || filter.After != nil || filter.Before != 0) {
		return view, fault.Input(fault.CodeInvalid, "after_task")
	}
	if filter.Before < 0 {
		return view, fault.Input(fault.CodeInvalid, "before")
	}
	if filter.After != nil && (*filter.After < 0 || filter.Before != 0) {
		return view, fault.Input(fault.CodeInvalid, "after")
	}
	limit := filter.Limit
	if limit == 0 {
		limit = taskview.TimelinePage
	}
	if limit < 1 || limit > taskview.TimelinePage {
		return view, fault.Input(fault.CodeInvalid, "limit")
	}
	e := s.d.Transactions.View(ctx, func(tx context.Context) error {
		out := &view.Snapshot
		p, e := viewer(tx)
		if e != nil {
			return e
		}
		if e = s.d.Authorization.Check(tx, p, "task.read", taskID); e != nil {
			return e
		}
		t, e := s.d.Tasks.GetTask(tx, p.Tenant, taskID)
		if e != nil {
			return e
		}
		view.Task = t
		*out, e = s.ReadFacts(tx, t)
		if e == nil {
			e = s.filterWait(tx, p, out)
		}
		if e == nil && out.Assignee != "" && out.Position.Status == flow.PhaseActive && out.Position.State == flow.StepExecuting {
			out.CanWait, e = s.allowed(tx, p, "task.wait", t.ID)
			if p.Kind == "agent" && (out.Execution == nil || claim.SubmitBlock(p, out.Position, *out.Execution) != "") {
				out.CanWait = false
			}
		}
		if e == nil {
			if out.CanAssign, e = s.allowed(tx, p, "execution.assign", taskID); e != nil {
				return e
			}
			out.CanClearWait = out.CanAssign && out.Wait != nil && out.Assignee != "" && out.Position.Status == flow.PhaseActive && out.Position.State == flow.StepExecuting
			if out.Assignee == "" && out.Position.Status == flow.PhaseActive {
				if p.Kind == "agent" {
					out.InitialAssignment, e = s.d.Initial.InitialScope(tx, p, t)
					if e != nil {
						return e
					}
				} else if out.CanAssign {
					out.InitialAssignment = "any"
				}
			}
			if out.CanManage, e = s.allowed(tx, p, "task.cancel", taskID); e != nil {
				return e
			}
			if out.CanSplit, e = s.canSplit(tx, p, t, *out); e != nil {
				return e
			}
			blocked := map[string]taskview.Reason{}
			why := func(action, code string, relevant bool) bool {
				if code != "" && relevant {
					blocked[action] = taskview.Reason{Code: code, Message: fault.Message(code)}
				}
				return code == ""
			}
			worker := p.Kind == "agent" || out.Assignee == p.ID
			out.CanReview = why(taskview.ActionReview, reviewBlock(p, t, *out), out.Review != nil)
			if out.CanReview {
				out.CanWait = true
				out.CanClearWait = out.Wait != nil
			}
			out.CanOpen = why(taskview.ActionOpen, claim.OpenBlock(p, out.Position, out.Assignee, out.Execution), worker)
			if out.Execution != nil {
				code := claim.SubmitBlock(p, out.Position, *out.Execution)
				if code == "" {
					if e := s.d.Flow.CheckSubmit(tx, t); errors.Is(e, fault.ErrConflict) {
						code = fault.CodeChildrenPending
					} else if e != nil {
						return e
					}
				}
				out.CanSubmit = why(taskview.ActionSubmit, code, worker)
			}
			if e = s.relations(tx, p, t, out); e != nil {
				return e
			}
			if view.CanComment, e = s.allowed(tx, p, "commit.append", taskID); e != nil {
				return e
			}
			if view.CanUpload, e = s.allowed(tx, p, "file.upload", taskID); e != nil {
				return e
			}
			if cred := claim.Credential(p); cred != "" && out.Execution != nil && (!out.Execution.Writable || !claim.Owns(p, *out.Execution)) {
				if view.ProgressFenced, e = s.d.Executions.CredentialBound(tx, t.Tenant, t.ID, cred); e != nil {
					return e
				}
			}
			if filter.After != nil || filter.AfterTask != nil {
				if filter.AfterTask != nil {
					view.Commits, e = s.d.Commits.AfterTask(tx, t.Tenant, t.ID, *filter.AfterTask, limit+1)
				} else {
					view.Commits, e = s.d.Commits.List(tx, t.Tenant, t.ID, *filter.After, limit+1)
				}
				if len(view.Commits) > limit {
					view.Commits, view.More = view.Commits[:limit], true
				}
			} else {
				view.Commits, e = s.d.Commits.Before(tx, t.Tenant, t.ID, filter.Before, limit+1)
				if len(view.Commits) > limit {
					view.Commits, view.Earlier = view.Commits[1:], true
				}
			}
			if e != nil {
				return e
			}
			out.Viewer = p.ID
			if out.ForMe, e = s.forMe(tx, p, t, *out); e != nil {
				return e
			}
			if out.Participants, e = s.d.Participants.ListParticipants(tx, t.Tenant, t.ID); e != nil {
				return e
			}
			if len(blocked) > 0 {
				out.Blocked = blocked
			}
		}
		return e
	})
	return view, e
}

// canSplit uses the execution already loaded for the detail or list row.
// Creation rechecks both authority and parent facts in its write transaction.
func (s *Query) canSplit(ctx context.Context, p identity.Principal, t task.Task, v taskview.Snapshot) (bool, error) {
	if reviewrule.SplitBlock(v.Position, v.Result, v.Review) != "" {
		return false, nil
	}
	if p.Kind == "agent" {
		if v.Execution == nil || claim.SubmitBlock(p, v.Position, *v.Execution) != "" {
			return false, nil
		}
		return s.allowed(ctx, p, "task.split", t.ID)
	}
	if ok, err := s.allowed(ctx, p, "task.plan", t.ID); err != nil || !ok {
		return false, err
	}
	return s.allowed(ctx, p, "task.create", p.Tenant)
}

// allowed distinguishes a policy denial from a failed lookup.
func (s *Query) allowed(ctx context.Context, p identity.Principal, op, id string) (bool, error) {
	err := s.d.Authorization.Check(ctx, p, op, id)
	if errors.Is(err, az.ErrForbidden) {
		return false, nil
	}
	return err == nil, err
}

// TaskFlow limits flow access to the operations used here.
type TaskFlow interface {
	flow.Reader
	flow.SubmitChecker
	// ReadFacts includes historical result details when detail is true.
	ReadFacts(context.Context, task.Task, bool) (flowfacts.Snapshot, error)
}
