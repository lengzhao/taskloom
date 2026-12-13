package taskview

import (
	"context"
	"errors"
	"slices"
	"strconv"

	"github.com/lengzhao/pluginkit"
	"github.com/lengzhao/taskloom/cap/acceptance"
	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/delivery"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/plan"
	"github.com/lengzhao/taskloom/cap/question"
	"github.com/lengzhao/taskloom/cap/task"
	"github.com/lengzhao/taskloom/cap/taskview"
	"github.com/lengzhao/taskloom/cap/unitofwork"
	"github.com/lengzhao/taskloom/domain/claim"
)

// TaskSource narrows inbox reads to possible actors; it grants no access.
type TaskSource interface {
	task.Lister
	InboxCandidates(ctx context.Context, tenant, subject, after string, limit int) ([]task.Task, error)
}

// TimelineSource adds a grouped read to the existing timeline dependency.
type TimelineSource interface {
	commit.Reader
	RejectedResults(ctx context.Context, tenant string, ids []string) (map[string]int, error)
}

// AssignmentReader joins the current assignee and assigning actor within
// the same read transaction, using the existing execution store.
type AssignmentReader interface {
	execution.Reader
	AssignedBy(ctx context.Context, tenant, taskID string) (string, error)
}

type QueryDeps struct {
	Commits       TimelineSource         `json:"commits"`
	Transactions  unitofwork.Viewer      `json:"transactions"`
	Tasks         TaskSource             `json:"tasks"`
	Flow          flow.Controller        `json:"flow"`
	Executions    AssignmentReader       `json:"executions"`
	Results       delivery.Reader        `json:"results"`
	Reviews       acceptance.Reader      `json:"reviews"`
	Identity      identity.Authenticator `json:"identity"`
	Authorization az.Authorizer          `json:"authorization"`
	// Questions keeps the snapshot and "waiting on" in step with open requests
	// for input; the query stays a read-only aggregation of eleven readers.
	Questions question.Reader `json:"questions"`
	// Plan shows the direct parent and subtasks, filtered by what the viewer may read.
	Plan plan.Reader `json:"plan"`
	// Participants tells askers whom a question may name; reviewed as the
	// twelfth reader of this read-only aggregation, no write capability.
	Participants az.ParticipantLister `json:"participants"`
}
type Query struct{ d QueryDeps }

func init() {
	pluginkit.Register("query/task", func(_ struct{}, d QueryDeps) (*Query, error) { return NewQuery(d) })
}

// NewQuery builds the read-only task view aggregation.
func NewQuery(d QueryDeps) (*Query, error) {
	{
		if d.Commits == nil || d.Transactions == nil || d.Tasks == nil || d.Flow == nil || d.Executions == nil || d.Results == nil || d.Reviews == nil || d.Identity == nil || d.Authorization == nil || d.Questions == nil || d.Plan == nil || d.Participants == nil {
			return nil, fault.ErrInput
		}
		return &Query{d}, nil
	}
}
func (s *Query) ReadFacts(ctx context.Context, t task.Task) (taskview.Snapshot, error) {
	return s.readFacts(ctx, t, true)
}

// List rows use the same actor rules but need neither execution details
// nor question bodies. A result is still needed for the unassigned wait.
func (s *Query) readFacts(ctx context.Context, t task.Task, detail bool) (taskview.Snapshot, error) {
	pos, e := s.d.Flow.Read(ctx, t)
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
	v, e := s.d.Results.CurrentResult(ctx, t.Tenant, t.ID, pos.RoundID)
	if e == nil {
		out.Result = &v
		if detail || pos.State == flow.StepAccepting {
			c, e := s.d.Commits.Get(ctx, t.Tenant, t.ID, v.CommitID)
			if e != nil {
				return out, e
			}
			out.ResultCommit = &c
			r, e := s.d.Reviews.LatestReview(ctx, t.Tenant, t.ID, v.CommitID)
			if e == nil {
				out.Review = &r
			} else if !errors.Is(e, fault.ErrNotFound) {
				return out, e
			} else if pos.State == flow.StepAccepting {
				// A result awaiting acceptance with no verdict yet is pending; nothing is stored for it.
				out.Review = &acceptance.Review{CommitID: v.CommitID, Reviewer: t.Owner, Outcome: acceptance.OutcomePending, BasisVersion: c.BasisVersion}
			}
		}
	} else if !errors.Is(e, fault.ErrNotFound) {
		return out, e
	}
	if pos.Status == flow.PhaseActive {
		qs, e := s.d.Questions.OpenQuestions(ctx, t.Tenant, t.ID, pos.RoundID)
		if e != nil {
			return out, e
		}
		for _, q := range qs {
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

func (s *Query) Read(ctx context.Context, token, taskID string, filter taskview.TimelineFilter) (taskview.View, error) {
	var view taskview.View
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
		p, e := s.d.Identity.Authenticate(tx, token)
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
			if out.CanAssign, e = s.allowed(tx, p, "execution.assign", taskID); e != nil {
				return e
			}
			if out.CanManage, e = s.allowed(tx, p, "task.cancel", taskID); e != nil {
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
			out.CanOpen = why(taskview.ActionOpen, openBlock(p, t, *out), worker)
			if out.Execution != nil {
				code := claim.SubmitBlock(p, t, out.Position, *out.Execution)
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
			if view.CanEdit, e = s.allowed(tx, p, "task.edit", taskID); e != nil {
				return e
			}
			if view.CanComment, e = s.allowed(tx, p, "commit.append", taskID); e != nil {
				return e
			}
			if filter.After != nil {
				view.Commits, e = s.d.Commits.List(tx, t.Tenant, t.ID, *filter.After, limit+1)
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
			planAction(p, t, out)
			out.Viewer, out.ForMe = p.ID, waitsOn(p, t, *out)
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

// allowed distinguishes a policy denial from a failed lookup.
func (s *Query) allowed(ctx context.Context, p identity.Principal, op, id string) (bool, error) {
	err := s.d.Authorization.Check(ctx, p, op, id)
	if errors.Is(err, az.ErrForbidden) {
		return false, nil
	}
	return err == nil, err
}

// Only the owner sees a plan action, and only for children they can read.
func planAction(p identity.Principal, t task.Task, v *taskview.Snapshot) {
	if !v.Position.WaitingOnSubtasks || v.NextActor != "" || p.ID != t.Owner || p.Kind != "human" {
		return
	}
	for _, c := range v.Children {
		if c.Required && c.Status == flow.PhaseCancelled {
			v.NextActor = taskview.ActorOwner
			return
		}
	}
}

// relations fills the direct parent and subtasks the viewer may read.
func (s *Query) relations(ctx context.Context, p identity.Principal, t task.Task, out *taskview.Snapshot) error {
	view := func(id string, required bool) (*taskview.PlanTask, error) {
		if ok, err := s.allowed(ctx, p, "task.read", id); !ok {
			return nil, err
		}
		other, e := s.d.Tasks.GetTask(ctx, t.Tenant, id)
		if e != nil {
			return nil, e
		}
		pos, e := s.d.Flow.Read(ctx, other)
		if e != nil {
			return nil, e
		}
		return &taskview.PlanTask{TaskID: other.ID, Title: other.Title, Required: required, Status: pos.Status, State: pos.State}, nil
	}
	l, e := s.d.Plan.Parent(ctx, t.Tenant, t.ID)
	if e == nil {
		if out.Parent, e = view(l.ParentID, l.Required); e != nil {
			return e
		}
	} else if !errors.Is(e, fault.ErrNotFound) {
		return e
	}
	children, e := s.d.Plan.Children(ctx, t.Tenant, t.ID)
	if e != nil {
		return e
	}
	for _, c := range children {
		v, e := view(c.ChildID, c.Required)
		if e != nil {
			return e
		}
		if v == nil {
			out.HiddenRequired = out.HiddenRequired || c.Required
			continue
		}
		out.Children = append(out.Children, *v)
	}
	return nil
}

// List derives every list row from the same facts as Read; it keeps no
// inbox or overview records, so it cannot drift from the tasks' real state.
func (s *Query) List(ctx context.Context, token string, f taskview.ListFilter) ([]taskview.Summary, string, error) {
	if f.Limit < 0 || f.Limit > taskview.MaxListLimit || (f.Limit > 0 && len(f.IDs) > 0) || (f.Limit == 0 && f.Cursor != "") {
		return nil, "", fault.Input(fault.CodeInvalid, "limit")
	}
	words, e := searchWords(f.Query)
	if e != nil {
		return nil, "", e
	}
	out, next := []taskview.Summary{}, ""
	e = s.d.Transactions.View(ctx, func(tx context.Context) error {
		p, e := s.d.Identity.Authenticate(tx, token)
		if e != nil {
			return e
		}
		// A deactivated member reads nothing, not an empty list.
		if e = s.d.Authorization.Check(tx, p, "tasks.list", p.Tenant); e != nil {
			return e
		}
		blocked := []taskview.Summary{}
		// add derives one row; it reports whether the row joined the page.
		add := func(t task.Task) error {
			// Check access before matching, so the time a request takes never
			// depends on what an unreadable task says.
			if ok, err := s.allowed(tx, p, "task.read", t.ID); !ok {
				return err
			}
			if len(words) > 0 && !matches(t, words) {
				return nil
			}
			v, e := s.readFacts(tx, t, false)
			if e != nil {
				return e
			}
			if v.Position.WaitingOnSubtasks && v.NextActor == "" && p.ID == t.Owner && p.Kind == "human" {
				if e = s.relations(tx, p, t, &v); e != nil {
					return e
				}
				planAction(p, t, &v)
			}
			row := taskview.Summary{Task: t, Position: v.Position, Assignee: v.Assignee, NextActor: v.NextActor, ForMe: waitsOn(p, t, v)}
			if f.Mine && !row.ForMe && !(v.Position.WaitingOnSubtasks && (v.Assignee == p.ID || (p.Kind == "human" && p.ID == t.Owner))) {
				return nil
			}
			if p.Kind == "agent" && p.OwnerID != "" && v.Assignee == p.ID && v.Position.Status == flow.PhaseActive {
				by, err := s.d.Executions.AssignedBy(tx, t.Tenant, t.ID)
				if err != nil {
					return err
				}
				if by == p.OwnerID {
					row.DelegatedBy = by
				}
			}
			if v.Assignee != "" && v.Position.Status == flow.PhaseActive && v.NextActor != taskview.ActorReviewer {
				ex, err := s.d.Executions.Current(tx, t.Tenant, t.ID)
				if err != nil && !errors.Is(err, fault.ErrNotFound) {
					return err
				}
				row.NeedsClaim = err != nil || !ex.Writable || ex.Subject != v.Assignee || ex.RoundID != v.Position.RoundID || ex.BasisVersion != t.BasisVersion
			}
			joined, e := s.d.Participants.ListParticipants(tx, t.Tenant, t.ID)
			if e != nil {
				return e
			}
			row.Joined = slices.Contains(joined, p.ID)
			l, e := s.d.Plan.Parent(tx, t.Tenant, t.ID)
			if e == nil {
				row.ParentID = l.ParentID
			} else if !errors.Is(e, fault.ErrNotFound) {
				return e
			}
			c, e := s.d.Commits.Last(tx, t.Tenant, t.ID)
			if e == nil {
				row.UpdatedAt = c.CreatedAt
			} else if !errors.Is(e, fault.ErrNotFound) {
				return e
			}
			switch {
			case !f.Mine || row.ForMe:
				out = append(out, row)
			default:
				blocked = append(blocked, row)
			}
			return nil
		}
		page := func(after string, limit int) ([]task.Task, error) {
			if f.Mine && len(f.IDs) == 0 {
				return s.d.Tasks.InboxCandidates(tx, p.Tenant, p.ID, after, limit)
			}
			if limit == 0 {
				return task.Pick(tx, s.d.Tasks, p.Tenant, f.IDs)
			}
			return s.d.Tasks.ListTasksAfter(tx, p.Tenant, after, limit)
		}
		if f.Limit == 0 {
			ts, e := page("", 0)
			if e != nil {
				return e
			}
			for _, t := range ts {
				if e = add(t); e != nil {
					return e
				}
			}
		} else {
			// Read bounded batches until the page is full or the tasks run out;
			// the cursor is the last task examined, shown or not.
			after, full := f.Cursor, false
			for !full {
				ts, e := page(after, f.Limit)
				if e != nil {
					return e
				}
				for _, t := range ts {
					if e = add(t); e != nil {
						return e
					}
					after = t.ID
					if full = len(out)+len(blocked) == f.Limit; full {
						break
					}
				}
				if !full && len(ts) < f.Limit {
					break // no more tasks: the list is complete
				}
			}
			if full {
				// A full page may also be the last; peek so a cursor always has more behind it.
				more, e := page(after, 1)
				if e != nil {
					return e
				}
				if len(more) > 0 {
					next = after
				}
			}
		}
		out = append(out, blocked...)
		ids := make([]string, 0, len(out))
		for _, row := range out {
			if row.Position.Status == flow.PhaseActive {
				ids = append(ids, row.Task.ID)
			}
		}
		if len(ids) > 0 {
			counts, err := s.d.Commits.RejectedResults(tx, p.Tenant, ids)
			if err != nil {
				return err
			}
			for i := range out {
				out[i].RejectedResults = counts[out[i].Task.ID]
			}
		}
		return nil
	})
	return out, next, e
}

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
	switch {
	case out.Review == nil:
		return fault.CodeStepNotOpen
	case out.Position.Status != flow.PhaseActive:
		return fault.CodeTaskNotActive
	case p.Kind != "human" || p.ID != t.Owner:
		return fault.CodeNotReviewer
	}
	return ""
}

// openBlock mirrors the Open command's checks, so the UI flag and the command
// cannot drift apart: an active task assigned to the caller, not yet claimed by
// it on the current basis.
func openBlock(p identity.Principal, t task.Task, out taskview.Snapshot) string {
	switch {
	case out.Position.Status != flow.PhaseActive:
		return fault.CodeTaskNotActive
	case p.Kind != "human" && (p.Kind != "agent" || p.CredentialID == ""):
		return fault.CodeCredentialRequired
	case out.Assignee != p.ID:
		return fault.CodeNotAssigned
	case out.Execution != nil && out.Execution.Writable && out.Execution.RoundID == out.Position.RoundID && out.Execution.BasisVersion == t.BasisVersion && claim.Owns(p, *out.Execution):
		// Already claimed by this caller on the current basis: continue it rather than claim again.
		return fault.CodeExecutionInProgress
	}
	return ""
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

// ReadResult uses the same task authorization and immutable commit storage as
// Read. No cursor registry or second copy of the result body is maintained.
func (s *Query) ReadResult(ctx context.Context, token, taskID, resultID, cursor string) (taskview.ResultPage, error) {
	out := taskview.ResultPage{TaskID: taskID, ResultID: resultID}
	offset := 0
	if cursor != "" {
		n, e := strconv.Atoi(cursor)
		if e != nil || n < 0 {
			return out, fault.Input(fault.CodeInvalid, "cursor")
		}
		offset = n
	}
	err := s.d.Transactions.View(ctx, func(tx context.Context) error {
		p, e := s.d.Identity.Authenticate(tx, token)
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
		c, e := s.d.Commits.Get(tx, t.Tenant, t.ID, resultID)
		if e != nil {
			return e
		}
		if c.Kind != delivery.KindResult {
			return fault.ErrNotFound
		}
		text := []rune(c.Body)
		if offset > len(text) {
			return fault.Input(fault.CodeInvalid, "cursor")
		}
		end := min(offset+taskview.ResultPageCharacters, len(text))
		out.Text = string(text[offset:end])
		if end < len(text) {
			out.NextCursor = strconv.Itoa(end)
		}
		out.Files, out.Links = c.Files, c.Links
		return nil
	})
	return out, err
}
