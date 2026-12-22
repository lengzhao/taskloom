package lark

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/lengzhao/taskloom/cap/acceptance"
	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/notify"
	"github.com/lengzhao/taskloom/cap/record"
	"github.com/lengzhao/taskloom/cap/task"
	"github.com/lengzhao/taskloom/cap/taskview"
)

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
		view, err := n.d.Queries.ReadForNotification(ctx, tenant, taskID)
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
			continue
		case w.waiting():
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
	return n.lookupName(ctx, subject, subject, true)
}

func (n *Notifier) lookupName(ctx context.Context, subject, fallback string, includeOwner bool) string {
	found, err := n.d.Members.ListActiveMembers(ctx, n.c.Tenant, az.MemberQuery{Subject: subject})
	if err != nil {
		slog.Default().Warn("lark notify: member unreadable", slog.String("error", err.Error()))
	}
	for _, m := range found {
		if includeOwner && m.Subject == subject && m.Kind == "agent" && m.OwnerID != "" {
			name := m.Name
			if name == "" {
				name = subject
			}
			return name + "（" + n.lookupName(ctx, m.OwnerID, m.OwnerID, false) + "）"
		}
		if m.Subject == subject && m.Name != "" {
			return m.Name
		}
	}
	return fallback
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
			in.Head, in.Summary = "期望结果", truncate(t.Goal, maxSummaryRunes)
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
			// Only the recipient's own assigned Agent can use the intake heading.
			// Never promote arbitrary question text to a trusted card title.
			const intakeTitle = "有人希望你的 Agent 处理任务"
			body, intake := strings.CutPrefix(q.Body, intakeTitle+"\n")
			if intake && q.Asker == v.Assignee && len(q.Options) == 2 &&
				q.Options[0] == "交给 Agent" && q.Options[1] == "自己处理" {
				for _, agent := range n.agentsOf(ctx, subject) {
					if agent.Subject == q.Asker {
						in.Title, in.Head = intakeTitle, "任务"
						in.Summary = truncate(v.Task.Title, 100) + "\n" + body
						break
					}
				}
			}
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
		switch r := v.Review; {
		case r != nil && r.Outcome == acceptance.OutcomeRejected:
			in.Head, in.Summary = headReturned, r.Reason

		}
	}
	return in
}

// agentsOf lists the person's own active Agents as assign targets.
func (n *Notifier) agentsOf(ctx context.Context, owner string) []agentOption {
	agents, err := n.d.Members.AgentsOf(ctx, n.c.Tenant, owner)
	if err != nil {
		slog.Default().Warn("lark notify: agents unreadable", slog.String("error", err.Error()))
		return nil
	}
	if len(agents) == 0 {
		return nil
	}
	counts := map[string]int{}
	for _, a := range agents {
		counts[a.Name]++
	}
	var out []agentOption
	for _, a := range agents {
		name := a.Name
		if name == "" {
			name = a.Subject
		}
		if name != a.Subject && counts[name] > 1 {
			name += "（" + a.Subject + "）"
		}
		out = append(out, agentOption{Subject: a.Subject, Name: name})
	}
	return out
}

// Owner notices are private and never replace an actionable waiting card.
func (n *Notifier) remindOwner(ctx context.Context, e record.Event) error {
	v, err := n.d.Queries.ReadForNotification(ctx, n.c.Tenant, e.Resource)
	if refused(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if v.NextActor != taskview.ActorAssignee || !n.isLark(v.Task.Owner) {
		return nil
	}
	claimed, err := n.d.Store.ClaimOwnerReminder(ctx, e.Tenant, e.Resource, e.Sequence)
	if err != nil || !claimed {
		return err
	}
	body := card(v.Task.Title, "orange", []any{obj{"tag": "div", "text": text(e.Operation)}, linkButton(n.link(e.Resource))})
	if _, err := n.api.send(ctx, n.feishuID(v.Task.Owner), body); err != nil {
		slog.WarnContext(ctx, "lark owner reminder failed", "task", e.Resource, "error", err)
	}
	return nil
}
