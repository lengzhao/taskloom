package taskview

import (
	"context"
	"errors"
	"slices"

	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/task"
	"github.com/lengzhao/taskloom/cap/taskview"
)

// List derives every list row from the same facts as Read; it keeps no
// inbox or overview records, so it cannot drift from the tasks' real state.
func (s *Query) List(ctx context.Context, token string, f taskview.ListFilter) ([]taskview.Summary, string, error) {
	if f.Limit < 0 || f.Limit > taskview.MaxListLimit || (f.Limit > 0 && len(f.IDs) > 0) || (f.Limit == 0 && f.Cursor != "") {
		return nil, "", fault.Input(fault.CodeInvalid, "limit")
	}
	switch f.Status {
	case "", flow.PhaseActive, flow.PhaseCompleted, flow.PhaseCancelled:
	default:
		return nil, "", fault.Input(fault.CodeInvalid, "status")
	}
	if f.Unassigned != nil && *f.Unassigned && f.Assignee != "" {
		return nil, "", fault.Input(fault.CodeInvalid, "unassigned")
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
			if f.ProjectID != "" && t.ProjectID != f.ProjectID {
				return nil
			}
			if (f.Owner != "" && t.Owner != f.Owner) || (f.ParentID != "" && t.ParentID != f.ParentID) {
				return nil
			}
			if len(words) > 0 && !matches(t, words) {
				return nil
			}
			v, e := s.readFacts(tx, t, false)
			if e != nil {
				return e
			}
			if (f.Status != "" && v.Position.Status != f.Status) || (f.Assignee != "" && v.Assignee != f.Assignee) || (f.Unassigned != nil && *f.Unassigned != (v.Assignee == "")) {
				return nil
			}
			if f.Reviewable && reviewBlock(p, t, v) != "" {
				return nil
			}
			if e := s.filterWait(tx, p, &v); e != nil {
				return e
			}
			ready, err := s.forMe(tx, p, t, v)
			if err != nil {
				return err
			}
			row := taskview.Summary{State: v.State, Task: t, Position: v.Position, Assignee: v.Assignee, NextActor: v.NextActor, ForMe: ready}
			if f.Mine && !row.ForMe && !(v.Position.WaitingOnSubtasks && (v.Assignee == p.ID || p.ID == t.Owner)) {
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
				if err == nil {
					v.Execution = &ex
				}
				row.NeedsClaim = err != nil || !ex.Writable || ex.Subject != v.Assignee
			}
			if row.CanSplit, e = s.canSplit(tx, p, t, v); e != nil {
				return e
			}
			joined, e := s.d.Participants.ListParticipants(tx, t.Tenant, t.ID)
			if e != nil {
				return e
			}
			row.Joined = slices.Contains(joined, p.ID)
			row.ParentID = t.ParentID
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
