package lark

import (
	"context"
	"strconv"
	"time"

	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/notify"
	"github.com/lengzhao/taskloom/cap/taskview"
)

// wait is what a task waits on one person for: the role, and the object that
// role acts on (see notify.Delivery), with the person's own view it was judged
// from, for the card and the own-action check to reuse. updated says the
// person's earlier handler card was on an older basis.
type wait struct {
	role    taskview.Actor
	object  string
	view    taskview.View
	updated bool
}

// waiting says the task waits on the person: a role was found (an empty wait
// has none).
func (w wait) waiting() bool { return w.role != "" }

// same says the record already covers this waiting: same role, same object.
// A handler record without an object predates keeping the basis there; it is
// taken as the current basis, so an upgrade sends no 要求已更新 card.
func (w wait) same(d notify.Delivery) bool {
	if d.Role != string(w.role) {
		return false
	}
	return d.Object == w.object || (d.Object == "" && w.role == taskview.ActorAssignee)
}

// waitingFor judges, from the person's own task view, whether and for what the
// task waits on them now; a refused read means not waiting.
func (n *Notifier) waitingFor(ctx context.Context, subject, taskID string) (wait, error) {
	v, err := n.read(ctx, subject, taskID)
	if err != nil {
		return wait{}, notRefused(err)
	}
	return waitOf(v), nil
}

// waitOf reads the waiting from a view read as the person (v.Viewer).
func waitOf(v taskview.View) wait {
	if !v.ForMe {
		return wait{}
	}
	w := wait{role: v.NextActor, view: v}
	switch v.NextActor {
	case taskview.ActorOwner:
		if v.Position.WaitingOnSubtasks {
			w.object = "plan"
		}
	case taskview.ActorAddressee:
		if q := questionFor(v, v.Viewer); q != nil {
			w.object = q.ID
		}
	case taskview.ActorReviewer:
		w.object = resultOf(v)
	case taskview.ActorAssignee:
		// A new basis is a new waiting: the handler must act on it again.
		w.object = strconv.FormatInt(v.Task.BasisVersion, 10)
	}
	return w
}

// questionFor is the first open question addressed to the person.
func questionFor(v taskview.View, subject string) *taskview.OpenQuestion {
	for i := range v.Questions {
		if v.Questions[i].Addressee == subject {
			return &v.Questions[i]
		}
	}
	return nil
}

// resultOf is the commit ID of the result under review, "" when none.
func resultOf(v taskview.View) string {
	if v.Result == nil {
		return ""
	}
	return v.Result.CommitID
}

// waitingOn is every task waiting on the person, from their own work list.
func (n *Notifier) waitingOn(ctx context.Context, subject string) (map[string]bool, error) {
	out := map[string]bool{}
	rows, err := n.list(ctx, subject, taskview.ListFilter{Mine: true})
	if err != nil {
		return out, err
	}
	for _, r := range rows {
		if r.ForMe {
			out[r.Task.ID] = true
		}
	}
	return out, nil
}

// notRefused drops a refusal, which only means not waiting.
// list reads the task list as subject; a refused read is an empty list.
func (n *Notifier) list(ctx context.Context, subject string, f taskview.ListFilter) ([]taskview.Summary, error) {
	token, release, err := n.d.Vouch.Vouch(ctx, n.c.Tenant, subject, via)
	if err != nil {
		return nil, notRefused(err)
	}
	defer release()
	rows, _, err := n.d.Queries.List(ctx, token, f)
	return rows, notRefused(err)
}

func notRefused(err error) error {
	if refused(err) {
		return nil
	}
	return err
}

// larkMembers lists the active people who signed in through Feishu.
func (n *Notifier) larkMembers(ctx context.Context) ([]string, error) {
	people, err := n.d.Members.ListActiveMembers(ctx, n.c.Tenant, az.MemberQuery{Kind: "human"})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range people {
		if n.isLark(p.Subject) {
			out = append(out, p.Subject)
		}
	}
	return out, nil
}

// ownAction says the viewer's own write made the task wait on them, judged by
// the fact behind the role they wait in (v.NextActor):
//   - addressee: they asked the question themself;
//   - reviewer: they wrote the result under review;
//   - owner: they wrote the last commit (creating or handing over a task
//     writes one);
//   - assignee: they made the assignment (assignedBy, read by the caller only
//     for this role). An assignment writes no commit, so it stays their own
//     until someone else writes after their last progress (an answer to their
//     question, a rejection).
func ownAction(v taskview.View, assignedBy string) bool {
	me := v.Viewer
	var last *commit.Commit
	if len(v.Commits) > 0 {
		last = &v.Commits[len(v.Commits)-1]
	}
	switch v.NextActor {
	case taskview.ActorAddressee:
		q := questionFor(v, me)
		return q != nil && q.Asker == me
	case taskview.ActorReviewer:
		return v.ResultCommit != nil && v.ResultCommit.Author == me
	case taskview.ActorOwner:
		return !v.Position.WaitingOnSubtasks && last != nil && last.Author == me
	case taskview.ActorAssignee:
		if assignedBy != me {
			return false
		}
		if last == nil || last.Author == me {
			return true
		}
		var since time.Time
		if v.Execution != nil {
			since = v.Execution.ProgressAt
		}
		return !last.CreatedAt.After(since)
	}
	return false
}
