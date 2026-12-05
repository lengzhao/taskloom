package lark

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"strings"
	"time"

	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/notify"
	"github.com/lengzhao/taskloom/cap/record"
	"github.com/lengzhao/taskloom/cap/taskview"
)

const (
	eventBatch = 100
	via        = "lark"
	noteMoved  = "已变化"
	noteDone   = "已处理"
)

// Sync handles the events after the saved cursor, or builds the baseline on
// the first run (or when the cursor fell below pruned events). Run calls it
// every PollSeconds. Only storage errors are returned; then the cursor stays
// and the batch is handled again. Feishu failures are logged and not retried.
func (n *Notifier) Sync(ctx context.Context) error {
	tenant := n.c.Tenant
	seq, ok, err := n.d.Store.NotifyCursor(ctx, tenant)
	if err != nil {
		return err
	}
	floor, err := n.d.Events.EventFloor(ctx)
	if err != nil {
		return err
	}
	if !ok || seq < floor {
		return n.baseline(ctx, floor)
	}
	for {
		events, err := n.d.Events.ReadEvents(ctx, tenant, seq, eventBatch)
		if err != nil || len(events) == 0 {
			return err
		}
		ids, access := map[string]bool{}, false
		for _, e := range events {
			switch e.Kind {
			case record.EventTaskChanged:
				ids[e.Resource] = true
			case record.EventAccessChanged:
				// A change of one task's people (a question to a new
				// participant, a participant added, leaving a project)
				// touches that task only; any other resource (membership,
				// project, a first login) may touch every task.
				_, err := n.d.Tasks.GetTask(ctx, tenant, e.Resource)
				switch {
				case err == nil:
					ids[e.Resource] = true
				case errors.Is(err, fault.ErrNotFound):
					access = true
				default:
					return err
				}
			}
		}
		if access {
			if err = n.addAccessTasks(ctx, ids); err != nil {
				return err
			}
		}
		for _, id := range sorted(ids) {
			if err = n.reconcile(ctx, id); err != nil {
				return err
			}
		}
		seq = events[len(events)-1].Sequence
		if err = n.d.Store.SetNotifyCursor(ctx, tenant, seq); err != nil {
			return err
		}
		if len(events) < eventBatch {
			return nil
		}
	}
}

// baseline moves the cursor to the newest event and records every task each
// Feishu member already waits on as known but not pushed: no backlog is sent.
func (n *Notifier) baseline(ctx context.Context, from int64) error {
	latest := from
	for {
		events, err := n.d.Events.ReadEvents(ctx, n.c.Tenant, latest, eventBatch)
		if err != nil {
			return err
		}
		if len(events) == 0 {
			break
		}
		latest = events[len(events)-1].Sequence
	}
	people, err := n.larkMembers(ctx)
	if err != nil {
		return err
	}
	for _, subject := range people {
		waiting, err := n.waitingOn(ctx, subject)
		if err != nil {
			return err
		}
		for id, role := range waiting {
			_, err := n.d.Store.Delivery(ctx, n.c.Tenant, subject, id)
			if err == nil {
				continue // a card from before keeps its message
			}
			if !errors.Is(err, fault.ErrNotFound) {
				return err
			}
			w, err := n.objectOf(ctx, subject, id, role)
			if err != nil {
				return err
			}
			if !w.waiting {
				continue
			}
			if err = n.d.Store.SaveDelivery(ctx, notify.Delivery{Tenant: n.c.Tenant, Subject: subject, TaskID: id, Role: string(role), Object: w.object}); err != nil {
				return err
			}
		}
	}
	return n.d.Store.SetNotifyCursor(ctx, n.c.Tenant, latest)
}

// addAccessTasks widens a batch with an access change to every task pushed
// before and every task some Feishu member now waits on.
func (n *Notifier) addAccessTasks(ctx context.Context, ids map[string]bool) error {
	known, err := n.d.Store.DeliveryTasks(ctx, n.c.Tenant)
	if err != nil {
		return err
	}
	for _, id := range known {
		ids[id] = true
	}
	people, err := n.larkMembers(ctx)
	if err != nil {
		return err
	}
	for _, subject := range people {
		waiting, err := n.waitingOn(ctx, subject)
		if err != nil {
			return err
		}
		for id := range waiting {
			ids[id] = true
		}
	}
	return nil
}

// reconcile brings one task's cards in line with who waits on it now.
func (n *Notifier) reconcile(ctx context.Context, taskID string) error {
	tenant := n.c.Tenant
	existing, err := n.d.Store.TaskDeliveries(ctx, tenant, taskID)
	if err != nil {
		return err
	}
	had := map[string]notify.Delivery{}
	candidates := map[string]bool{}
	for _, d := range existing {
		had[d.Subject], candidates[d.Subject] = d, true
	}
	title := "任务"
	t, err := n.d.Tasks.GetTask(ctx, tenant, taskID)
	switch {
	case err == nil:
		title = t.Title
		view, err := n.read(ctx, t.Owner, taskID)
		switch {
		case err == nil:
			candidates[view.Task.Owner] = true
			for _, p := range view.Participants {
				candidates[p] = true
			}
		case !refused(err):
			return err
		default:
			slog.Default().Warn("lark notify: task unreadable as its owner; expiring known cards only",
				slog.String("task", taskID), slog.String("error", err.Error()))
		}
	case !errors.Is(err, fault.ErrNotFound):
		return err
	}
	link := n.link(taskID)
	for _, subject := range sorted(candidates) {
		if !n.isLark(subject) {
			continue
		}
		w, err := n.waitingFor(ctx, subject, taskID)
		if err != nil {
			return err
		}
		d, has := had[subject]
		switch {
		case w.waiting && has && w.same(d):
		case w.waiting:
			if has && d.MessageID != "" {
				n.expire(ctx, d.MessageID, title, link, noteMoved)
			}
			if err = n.push(ctx, subject, taskID, w); err != nil {
				return err
			}
		case has:
			if d.MessageID != "" {
				n.expire(ctx, d.MessageID, title, link, noteDone)
			}
			if err = n.d.Store.DeleteDelivery(ctx, tenant, subject, taskID); err != nil {
				return err
			}
		}
	}
	return nil
}

// push sends the card for the role the person now waits in and records it.
// Their own action, an unrenderable role or a failed send is recorded as
// known but not pushed, and never retried. Once a send was attempted the
// record is saved even if ctx was cancelled: delivery is then uncertain, and
// a missed card beats a duplicate one.
func (n *Notifier) push(ctx context.Context, subject, taskID string, w wait) error {
	rec := notify.Delivery{Tenant: n.c.Tenant, Subject: subject, TaskID: taskID, Role: string(w.role), Object: w.object}
	view := w.view
	if view == nil {
		v, err := n.read(ctx, subject, taskID)
		if err != nil && !refused(err) {
			return err
		}
		if err != nil {
			return n.d.Store.SaveDelivery(ctx, rec)
		}
		view = &v
	}
	own, err := n.ownAction(ctx, *view, subject, w.role)
	if err != nil {
		return err
	}
	if own {
		return n.d.Store.SaveDelivery(ctx, rec)
	}
	body := renderCard(n.cardFor(ctx, *view, subject, w.role))
	if body == nil {
		return n.d.Store.SaveDelivery(ctx, rec)
	}
	id, err := n.api.send(ctx, strings.TrimPrefix(subject, n.c.Provider+":"), body)
	if err != nil {
		slog.Default().Warn("lark notify: send failed; not retried", slog.String("task", taskID),
			slog.String("subject", subject), slog.String("error", err.Error()))
	}
	rec.MessageID = id
	if err = n.d.Store.SaveDelivery(context.WithoutCancel(ctx), rec); err != nil {
		return err
	}
	return ctx.Err()
}

// expire turns a sent card static; a failure only leaves its buttons, which
// the callback refuses once the record no longer names that message.
func (n *Notifier) expire(ctx context.Context, messageID, title, link, note string) {
	if err := n.api.update(ctx, messageID, renderDone(title, link, note)); err != nil {
		slog.Default().Warn("lark notify: card update failed", slog.String("message", messageID), slog.String("error", err.Error()))
	}
}

func (n *Notifier) cardFor(ctx context.Context, v taskview.View, subject string, role taskview.Actor) cardInput {
	in := cardInput{TaskID: v.Task.ID, Title: v.Task.Title, Role: string(role), Link: n.link(v.Task.ID), Summary: v.Task.Goal}
	switch role {
	case taskview.ActorAddressee:
		if q := questionFor(v, subject); q != nil {
			in.QuestionID, in.Summary = q.ID, q.Body
		}
	case taskview.ActorReviewer:
		in.ResultID = resultOf(v)
		if v.ResultCommit != nil {
			in.Summary = v.ResultCommit.Body
		}
	case taskview.ActorOwner:
		in.Self = subject
		in.Agents = n.agentsOf(ctx, subject)
	case taskview.ActorAssignee:
		in.Agents = n.agentsOf(ctx, subject)
	}
	return in
}

// agentsOf lists the person's own active Agents, at most three, as assign targets.
func (n *Notifier) agentsOf(ctx context.Context, owner string) []agentOption {
	agents, err := n.d.Members.ListActiveMembers(ctx, n.c.Tenant, az.MemberQuery{Kind: "agent"})
	if err != nil {
		slog.Default().Warn("lark notify: agents unreadable", slog.String("error", err.Error()))
		return nil
	}
	var out []agentOption
	for _, a := range agents {
		if a.OwnerID == owner && len(out) < maxAgentButtons {
			name := a.Name
			if name == "" {
				name = a.Subject
			}
			out = append(out, agentOption{Subject: a.Subject, Name: name})
		}
	}
	return out
}

// read reads the task page as the person, through a vouched token.
func (n *Notifier) read(ctx context.Context, subject, taskID string) (taskview.View, error) {
	token, release, err := n.d.Vouch.Vouch(ctx, n.c.Tenant, subject, via)
	if err != nil {
		return taskview.View{}, err
	}
	defer release()
	return n.d.Queries.Read(ctx, token, taskID, taskview.TimelineFilter{Limit: 1})
}

// refused says the person may not read the task (unknown, not a human,
// inactive, or no access): they are not waiting. Any other error is a fault
// that must stop the batch.
func refused(err error) bool {
	return errors.Is(err, az.ErrForbidden) || errors.Is(err, identity.ErrUnauthenticated) || errors.Is(err, fault.ErrNotFound)
}

// wait is what a task waits on one person for: the role, and the object that
// role acts on, read from their own view (see notify.Delivery). view is that
// view when it was read (addressee and reviewer), for the card to reuse.
type wait struct {
	waiting bool
	role    taskview.Actor
	object  string
	view    *taskview.View
}

// same says the record already covers this waiting: same role, same object.
func (w wait) same(d notify.Delivery) bool { return d.Role == string(w.role) && d.Object == w.object }

// waitingFor judges whether and for what the task waits on the person now.
func (n *Notifier) waitingFor(ctx context.Context, subject, taskID string) (wait, error) {
	role, waiting, err := n.waitingRole(ctx, subject, taskID)
	if err != nil || !waiting {
		return wait{}, err
	}
	return n.objectOf(ctx, subject, taskID, role)
}

// objectOf reads, for the roles that act on one object, which object that is
// in the person's own view; a refused read means not waiting.
func (n *Notifier) objectOf(ctx context.Context, subject, taskID string, role taskview.Actor) (wait, error) {
	w := wait{waiting: true, role: role}
	if role != taskview.ActorAddressee && role != taskview.ActorReviewer {
		return w, nil
	}
	v, err := n.read(ctx, subject, taskID)
	if err != nil {
		return wait{}, notRefused(err)
	}
	w.view = &v
	if role == taskview.ActorAddressee {
		if q := questionFor(v, subject); q != nil {
			w.object = q.ID
		}
	} else {
		w.object = resultOf(v)
	}
	return w, nil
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

// waitingRole is the role the task waits on the person in, judged by their own
// list row; a refused read means not waiting.
func (n *Notifier) waitingRole(ctx context.Context, subject, taskID string) (taskview.Actor, bool, error) {
	token, release, err := n.d.Vouch.Vouch(ctx, n.c.Tenant, subject, via)
	if err != nil {
		return "", false, notRefused(err)
	}
	defer release()
	rows, _, err := n.d.Queries.List(ctx, token, taskview.ListFilter{IDs: []string{taskID}})
	if err != nil {
		return "", false, notRefused(err)
	}
	for _, r := range rows {
		if r.Task.ID == taskID && r.ForMe {
			return r.NextActor, true, nil
		}
	}
	return "", false, nil
}

// waitingOn is every task waiting on the person, from their own work list.
func (n *Notifier) waitingOn(ctx context.Context, subject string) (map[string]taskview.Actor, error) {
	out := map[string]taskview.Actor{}
	token, release, err := n.d.Vouch.Vouch(ctx, n.c.Tenant, subject, via)
	if err != nil {
		return out, notRefused(err)
	}
	defer release()
	rows, _, err := n.d.Queries.List(ctx, token, taskview.ListFilter{Mine: true})
	if err != nil {
		return out, notRefused(err)
	}
	for _, r := range rows {
		if r.ForMe {
			out[r.Task.ID] = r.NextActor
		}
	}
	return out, nil
}

// notRefused drops a refusal, which only means not waiting.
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

func (n *Notifier) isLark(subject string) bool {
	return strings.HasPrefix(subject, n.c.Provider+":") && len(subject) > len(n.c.Provider)+1
}

func (n *Notifier) link(taskID string) string { return n.c.AppURL + "#/task/" + taskID }

// ownAction says the person's own write made the task wait on them, judged by
// the fact behind each role: the question's asker, the result's author, who
// made the assignment, or, for the owner, the last commit (creating or handing
// over a task writes one). An assignment writes no commit, so a self-assignment
// stays theirs until someone else writes after it (an answer, a rejection).
func (n *Notifier) ownAction(ctx context.Context, v taskview.View, subject string, role taskview.Actor) (bool, error) {
	var last *commit.Commit
	if len(v.Commits) > 0 {
		last = &v.Commits[len(v.Commits)-1]
	}
	switch role {
	case taskview.ActorAddressee:
		q := questionFor(v, subject)
		return q != nil && q.Asker == subject, nil
	case taskview.ActorReviewer:
		return v.ResultCommit != nil && v.ResultCommit.Author == subject, nil
	case taskview.ActorAssignee:
		by, err := n.d.Tasks.AssignedBy(ctx, n.c.Tenant, v.Task.ID)
		if err != nil || by != subject {
			return false, err
		}
		since := time.Time{}
		if v.Execution != nil {
			since = v.Execution.ProgressAt
		}
		return last == nil || last.Author == subject || !last.CreatedAt.After(since), nil
	case taskview.ActorOwner:
		return last != nil && last.Author == subject, nil
	}
	return false, nil
}

func sorted(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
