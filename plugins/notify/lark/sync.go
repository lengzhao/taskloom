package lark

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lengzhao/taskloom/cap/acceptance"
	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/notify"
	"github.com/lengzhao/taskloom/cap/record"
	"github.com/lengzhao/taskloom/cap/task"
	"github.com/lengzhao/taskloom/cap/taskview"
)

const (
	eventBatch = 100
	via        = "lark"
	noteMoved  = "已变化"
	// The note a card ends with once the task stops waiting on the person.
	noteDone      = "已处理"
	noteAnswered  = "已回答"
	noteCompleted = "任务已完成"
	noteCancelled = "任务已取消"
	noteHandedOn  = "已转交他人"
	// roleJoined records someone who takes part in a task that does not wait
	// on them: told about it once if they were explicitly added, never again.
	roleJoined = "participant"
)

// Sync handles the events after the saved cursor, or builds the baseline on
// the first run (or when the cursor fell below pruned events). Run calls it
// every PollSeconds. Only storage errors are returned; then the cursor stays
// and the batch is handled again. Feishu failures are logged and not retried
// (topic replies are retried a few times first). With topics on, the due
// group creates are retried (retryGroups) and the root cards held back by the
// refresh interval are flushed at the end.
func (n *Notifier) Sync(ctx context.Context) error {
	n.names, n.active, n.agents = nil, nil, nil
	if err := n.syncEvents(ctx); err != nil || !n.c.Topics {
		return err
	}
	if err := n.retryGroups(ctx); err != nil {
		return err
	}
	return n.flushDirty(ctx)
}

func (n *Notifier) syncEvents(ctx context.Context) error {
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
		if seq, err = n.baseline(ctx, floor); err != nil {
			return err
		}
		return n.markTopicsStart(ctx, seq)
	}
	if err = n.markTopicsStart(ctx, seq); err != nil {
		return err
	}
	for {
		events, err := n.d.Events.ReadEvents(ctx, tenant, seq, eventBatch)
		if err != nil || len(events) == 0 {
			return err
		}
		ids, projects, access, groups := map[string]bool{}, map[string]bool{}, false, false
		for _, e := range events {
			switch e.Kind {
			case record.EventTaskChanged:
				ids[e.Resource] = true
			case record.EventAccessChanged:
				// A change of one task's people (a question to a new
				// participant, a participant added, leaving a project)
				// touches that task only; any other resource (membership,
				// project, a first login) may touch every task. A project
				// resyncs its own group; anything else (a member activated
				// or deactivated, a first login) every group.
				_, err := n.d.Tasks.GetTask(ctx, tenant, e.Resource)
				switch {
				case err == nil:
					ids[e.Resource] = true
				case errors.Is(err, fault.ErrNotFound):
					access = true
					if n.c.Topics && !groups {
						isProject, err := n.addProject(ctx, projects, e.Resource)
						if err != nil {
							return err
						}
						groups = !isProject
					}
				default:
					return err
				}
			}
		}
		if groups {
			chats, err := n.d.Store.ProjectChats(ctx, tenant)
			if err != nil {
				return err
			}
			for _, c := range chats {
				projects[c.ProjectID] = true
			}
		}
		for _, id := range sorted(projects) {
			if _, _, err = n.syncGroup(ctx, id); err != nil {
				return err
			}
		}
		if access {
			if err = n.addAccessTasks(ctx, ids); err != nil {
				return err
			}
		}
		// With topics on, the topic comes first: it is opened (moving
		// existing cards into it) and new commits are replied before a new
		// action card lands in it.
		for _, id := range sorted(ids) {
			if n.c.Topics {
				if err = n.topic(ctx, id); err != nil {
					return err
				}
			}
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

// addProject adds resource to projects when it names a project that already
// has a topic group: its name and members are synced. A project without a
// group gets one when its first task is pushed. isProject says resource
// names a project.
func (n *Notifier) addProject(ctx context.Context, projects map[string]bool, resource string) (isProject bool, err error) {
	_, err = n.d.Projects.GetProject(ctx, n.c.Tenant, resource)
	switch {
	case err == nil:
	case errors.Is(err, fault.ErrNotFound):
		return false, nil
	default:
		return false, err
	}
	_, err = n.d.Store.ProjectChat(ctx, n.c.Tenant, resource)
	switch {
	case err == nil:
		projects[resource] = true
		return true, nil
	case errors.Is(err, fault.ErrNotFound):
		return true, nil
	}
	return true, err
}

// markTopicsStart records, with topics on and only the first time, the cursor
// topics start from: tasks created after it are new to the group and mirrored
// from their first commit. It is read once per Notifier.
func (n *Notifier) markTopicsStart(ctx context.Context, cursor int64) error {
	if !n.c.Topics || n.topicsStart != nil {
		return nil
	}
	seq, ok, err := n.d.Store.TopicsStart(ctx, n.c.Tenant)
	if err != nil {
		return err
	}
	if !ok {
		if err = n.d.Store.SetTopicsStart(ctx, n.c.Tenant, cursor); err != nil {
			return err
		}
		seq = cursor
	}
	n.topicsStart = &seq
	return nil
}

// baseline moves the cursor to the newest event, which it returns, and
// records every task each Feishu member already waits on as known but not
// pushed: no backlog is sent.
func (n *Notifier) baseline(ctx context.Context, floor int64) (int64, error) {
	latest, err := n.d.Events.LastEventSequence(ctx, n.c.Tenant)
	if err != nil {
		return 0, err
	}
	latest = max(latest, floor)
	people, err := n.larkMembers(ctx)
	if err != nil {
		return 0, err
	}
	for _, subject := range people {
		// The whole list, not only the person's work: tasks they already
		// take part in are known too, so no backlog of invitations is pushed.
		rows, err := n.list(ctx, subject, taskview.ListFilter{})
		if err != nil {
			return 0, err
		}
		for _, r := range rows {
			if !r.ForMe && !r.Joined {
				continue
			}
			id := r.Task.ID
			_, err := n.d.Store.Delivery(ctx, n.c.Tenant, subject, id)
			if err == nil {
				continue // a card from before keeps its message
			}
			if !errors.Is(err, fault.ErrNotFound) {
				return 0, err
			}
			rec := notify.Delivery{Tenant: n.c.Tenant, Subject: subject, TaskID: id, Role: roleJoined}
			if r.ForMe {
				w, err := n.waitingFor(ctx, subject, id)
				if err != nil {
					return 0, err
				}
				if w.waiting() {
					rec.Role, rec.Object = string(w.role), w.object
				} else if !r.Joined {
					continue
				}
			}
			if err = n.d.Store.SaveDelivery(ctx, rec); err != nil {
				return 0, err
			}
		}
	}
	return latest, n.d.Store.SetNotifyCursor(ctx, n.c.Tenant, latest)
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
	candidates, joined := map[string]bool{}, map[string]bool{}
	// waits holds the views already read: the owner's, read to find the
	// candidates, also says whether the task waits on the owner.
	waits := map[string]wait{}
	for _, d := range existing {
		had[d.Subject], candidates[d.Subject] = d, true
	}
	title := "任务"
	var owned *taskview.View // the owner's view, when readable
	t, err := n.d.Tasks.GetTask(ctx, tenant, taskID)
	switch {
	case err == nil:
		title = t.Title
		view, err := n.read(ctx, t.Owner, taskID)
		switch {
		case err == nil:
			owned = &view
			candidates[view.Task.Owner] = true
			waits[view.Task.Owner] = waitOf(view)
			for _, p := range view.Participants {
				candidates[p], joined[p] = true, true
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
		w, ok := waits[subject]
		if !ok {
			if w, err = n.waitingFor(ctx, subject, taskID); err != nil {
				return err
			}
		}
		d, has := had[subject]
		switch {
		case w.waiting() && has && w.same(d):
			if d.Object != w.object { // a record from before keeping the basis
				d.Object = w.object
				if err = n.d.Store.SaveDelivery(ctx, d); err != nil {
					return err
				}
			}
		case w.waiting():
			// A new basis for the same handler: the requirement changed.
			w.updated = has && d.Role == string(taskview.ActorAssignee) && w.role == taskview.ActorAssignee
			if has && d.MessageID != "" {
				// Still waited on, for something else: 已变化, unless what the
				// card asked was done (an answered question says so).
				n.expire(ctx, d, title, link, noteMoved, owned)
			}
			if err = n.push(ctx, subject, taskID, w); err != nil {
				return err
			}
		case has && joined[subject]:
			// No longer waited on but still taking part: keep them known, so
			// the end of a waiting is never taken for an invitation.
			if d.Role == roleJoined {
				continue
			}
			if d.MessageID != "" {
				n.expire(ctx, d, title, link, endNote(owned, d), owned)
			}
			if err = n.d.Store.SaveDelivery(ctx, notify.Delivery{Tenant: tenant, Subject: subject, TaskID: taskID, Role: roleJoined}); err != nil {
				return err
			}
		case has:
			if d.MessageID != "" {
				n.expire(ctx, d, title, link, endNote(owned, d), owned)
			}
			if err = n.d.Store.DeleteDelivery(ctx, tenant, subject, taskID); err != nil {
				return err
			}
		case joined[subject]:
			if err = n.invite(ctx, subject, t); err != nil {
				return err
			}
		}
	}
	return nil
}

// push sends the card for the role the person now waits in (deliver picks
// the topic or a DM) and records it.
// Their own action, an unrenderable role or a failed send is recorded as
// known but not pushed, and never retried. Once a send was attempted the
// record is saved even if ctx was cancelled: delivery is then uncertain, and
// a missed card beats a duplicate one.
func (n *Notifier) push(ctx context.Context, subject, taskID string, w wait) error {
	rec, err := n.sendCard(ctx, subject, taskID, w)
	if err != nil {
		return err
	}
	return n.record(ctx, rec)
}

// sendCard sends the card push records, and returns the record to save:
// MessageID "" when nothing was sent (their own action, an unrenderable role
// or a failed send). Only storage faults are returned, before any send.
func (n *Notifier) sendCard(ctx context.Context, subject, taskID string, w wait) (notify.Delivery, error) {
	rec := notify.Delivery{Tenant: n.c.Tenant, Subject: subject, TaskID: taskID, Role: string(w.role), Object: w.object}
	by := ""
	if w.role == taskview.ActorAssignee {
		var err error
		if by, err = n.d.Tasks.AssignedBy(ctx, n.c.Tenant, taskID); err != nil {
			return rec, err
		}
	}
	if ownAction(w.view, by) {
		return rec, nil
	}
	in := n.cardFor(ctx, subject, w)
	if renderCard(in) == nil {
		return rec, nil
	}
	id, err := n.deliver(ctx, subject, taskID, in)
	rec.MessageID = id
	return rec, err
}

// record saves a delivery whose send was attempted, even if ctx was
// cancelled, then reports the cancellation.
func (n *Notifier) record(ctx context.Context, rec notify.Delivery) error {
	if err := n.d.Store.SaveDelivery(context.WithoutCancel(ctx), rec); err != nil {
		return err
	}
	return ctx.Err()
}

// expire turns a sent card static; a failure only leaves its buttons, which
// the callback refuses once the record no longer names that message.
// invite tells a participant the task does not wait on that someone added
// them, once: only an explicit addition by someone else is pushed, every
// other way of joining is just recorded. The card has no buttons and is never
// updated, so its message ID is not kept.
func (n *Notifier) invite(ctx context.Context, subject string, t task.Task) error {
	rec := notify.Delivery{Tenant: n.c.Tenant, Subject: subject, TaskID: t.ID, Role: roleJoined}
	by, err := n.d.Tasks.InvitedBy(ctx, az.Participant{Tenant: n.c.Tenant, TaskID: t.ID, Subject: subject})
	if err != nil {
		return err
	}
	if by == "" || by == subject {
		return n.d.Store.SaveDelivery(ctx, rec)
	}
	body := renderJoined(t.Title, t.Goal, n.nameOf(ctx, by), n.link(t.ID))
	if _, err = n.api.send(ctx, strings.TrimPrefix(subject, n.c.Provider+":"), body); err != nil {
		slog.Default().Warn("lark notify: send failed; not retried", slog.String("task", t.ID),
			slog.String("subject", subject), slog.String("error", err.Error()))
	}
	// As in push: a cancelled send may have arrived, so it is still recorded.
	if err = n.d.Store.SaveDelivery(context.WithoutCancel(ctx), rec); err != nil {
		return err
	}
	return ctx.Err()
}

// nameOf is a member's display name, or the subject when it has none.
func (n *Notifier) nameOf(ctx context.Context, subject string) string {
	found, err := n.d.Members.ListActiveMembers(ctx, n.c.Tenant, az.MemberQuery{Subject: subject})
	if err != nil {
		slog.Default().Warn("lark notify: member unreadable", slog.String("error", err.Error()))
	}
	for _, m := range found {
		if m.Subject == subject && m.Name != "" {
			return m.Name
		}
	}
	return subject
}

// endNote says why a task stopped waiting on the person d recorded, from
// the owner's view (nil when unreadable): it ended, the person's part went to
// someone else, or anything else.
func endNote(v *taskview.View, d notify.Delivery) string {
	switch {
	case v == nil:
		return noteDone
	case v.Position.Status == flow.PhaseCompleted:
		return noteCompleted
	case v.Position.Status == flow.PhaseCancelled:
		return noteCancelled
	case d.Role == string(taskview.ActorAssignee) && v.Assignee != "" && v.Assignee != d.Subject,
		d.Role == string(taskview.ActorOwner) && v.Task.Owner != d.Subject:
		return noteHandedOn
	}
	return noteDone
}

// expire turns the card d records static. It keeps what the card was about
// (doneInput) and ends with note; when that card's own question was answered
// or its result reviewed, the generic 已处理 or 已变化 gives way to saying so.
func (n *Notifier) expire(ctx context.Context, d notify.Delivery, title, link, note string, owned *taskview.View) {
	in := n.doneInput(ctx, d, owned)
	if in.Outcome != "" && (note == noteDone || note == noteMoved) {
		note = in.Note
	}
	if err := n.api.update(ctx, d.MessageID, renderDone(title, link, note, in)); err != nil {
		slog.Default().Warn("lark notify: card update failed", slog.String("message", d.MessageID), slog.String("error", err.Error()))
	}
}

// doneInput reads back what a card was about: the question (its asker, text
// and options, and the answer once given) for an addressee, the submitted
// result (and its review, when the owner's view still shows it) for a
// reviewer, the goal otherwise. A fact it cannot read is left out: the card
// still turns static.
func (n *Notifier) doneInput(ctx context.Context, d notify.Delivery, owned *taskview.View) doneInput {
	tenant, taskID := n.c.Tenant, d.TaskID
	get := func(id string) (commit.Commit, bool) {
		if id == "" {
			return commit.Commit{}, false
		}
		c, err := n.d.Tasks.Get(ctx, tenant, taskID, id)
		if err != nil {
			if !errors.Is(err, fault.ErrNotFound) {
				slog.Default().Warn("lark notify: card commit unreadable", slog.String("task", taskID), slog.String("error", err.Error()))
			}
			return commit.Commit{}, false
		}
		return c, true
	}
	var in doneInput
	switch d.Role {
	case string(taskview.ActorAddressee):
		q, err := n.d.Tasks.GetQuestion(ctx, tenant, taskID, d.Object)
		if err != nil {
			if !errors.Is(err, fault.ErrNotFound) {
				slog.Default().Warn("lark notify: card question unreadable", slog.String("task", taskID), slog.String("error", err.Error()))
			}
			return in
		}
		if qc, ok := get(q.CommitID); ok {
			in.Head, in.Summary, in.Options = n.nameOf(ctx, qc.Author)+" 的提问", qc.Body, qc.Options
		}
		if ac, ok := get(q.AnswerCommitID); ok {
			in.Outcome, in.Note = n.nameOf(ctx, ac.Author)+" 的回答："+ac.Body, noteAnswered
		}
	case string(taskview.ActorReviewer):
		if rc, ok := get(d.Object); ok {
			in.Head, in.Summary = "提交的结果", rc.Body
		}
		if owned != nil && owned.Review != nil && owned.Review.CommitID == d.Object {
			switch owned.Review.Outcome {
			case acceptance.OutcomeApproved:
				in.Outcome, in.Note = "验收通过", "已验收"
			case acceptance.OutcomeRejected:
				in.Outcome, in.Note = "已退回："+owned.Review.Reason, "已验收"
			}
		}
	default:
		if t, err := n.d.Tasks.GetTask(ctx, tenant, taskID); err == nil && t.Goal != "" {
			in.Head, in.Summary = "期望结果", t.Goal
		}
	}
	return in
}

func (n *Notifier) cardFor(ctx context.Context, subject string, w wait) cardInput {
	v, role := w.view, w.role
	in := cardInput{TaskID: v.Task.ID, Title: v.Task.Title, Role: string(role), Link: n.link(v.Task.ID), Summary: v.Task.Goal}
	switch role {
	case taskview.ActorAddressee:
		if q := questionFor(v, subject); q != nil {
			in.QuestionID, in.Summary = q.ID, q.Body
			in.Options, in.Recommended = q.Options, q.Recommended
		}
	case taskview.ActorReviewer:
		in.ResultID = resultOf(v)
		if v.ResultCommit != nil {
			in.Summary = v.ResultCommit.Body
		}
	case taskview.ActorOwner:
		if v.Position.WaitingOnSubtasks {
			in.Private = true
			in.Head, in.Summary = "等你调整计划", "必需子任务已取消，请检查是否需要重开或改为非必需。"
			break
		}
		in.Self = subject
		in.Agents = n.agentsOf(ctx, subject)
	case taskview.ActorAssignee:
		in.Agents = n.agentsOf(ctx, subject)
		switch r := v.Review; {
		case r != nil && r.Outcome == acceptance.OutcomeRejected && r.BasisVersion == v.Task.BasisVersion:
			in.Head, in.Summary = headReturned, r.Reason
		case w.updated || (v.ResultCommit != nil && v.ResultCommit.BasisVersion < v.Task.BasisVersion):
			// The handler's card or result predates the requirement.
			in.Head = headUpdated
		}
	}
	return in
}

// agentsOf lists the person's own active Agents, at most three, as assign targets.
func (n *Notifier) agentsOf(ctx context.Context, owner string) []agentOption {
	agents, err := n.d.Members.AgentsOf(ctx, n.c.Tenant, owner)
	if err != nil {
		slog.Default().Warn("lark notify: agents unreadable", slog.String("error", err.Error()))
		return nil
	}
	var out []agentOption
	for _, a := range agents[:min(len(agents), maxAgentButtons)] {
		name := a.Name
		if name == "" {
			name = a.Subject
		}
		out = append(out, agentOption{Subject: a.Subject, Name: name})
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

// isLark says the subject is a Feishu member Taskloom can name to Feishu:
// it carries the provider prefix and, under idType open_id, an open_id
// ("ou_..."). A lark:<user_id> identity left from before a switch to open_id
// gets no cards and is in no group.
func (n *Notifier) isLark(subject string) bool {
	return strings.HasPrefix(subject, n.c.Provider+":") && len(subject) > len(n.c.Provider)+1 &&
		(n.c.IDType != "open_id" || strings.HasPrefix(n.feishuID(subject), "ou_"))
}

func (n *Notifier) link(taskID string) string { return n.c.AppURL + "#/task/" + taskID }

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

func sorted(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
