package lark

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/notify"
	"github.com/lengzhao/taskloom/cap/taskview"
)

const (
	// refreshInterval is the least time between two updates of one root card.
	refreshInterval = 10 * time.Second
	statusDone      = "已完成"
	statusCancel    = "已取消"
	// noteMovedToGroup is the note left on a DM card moved into a topic.
	noteMovedToGroup = "已移到项目群"
)

// topic keeps one project task's topic: opened with a root card the first
// time, then new commits replied into it and the root card refreshed. A task
// created before topics started opens as a baseline (earlier commits are not
// replayed); a newer one is mirrored from its first commit. A task outside any project, or
// one its owner can no longer read, is left alone.
func (n *Notifier) topic(ctx context.Context, taskID string) error {
	tenant := n.c.Tenant
	t, err := n.d.Tasks.GetTask(ctx, tenant, taskID)
	if errors.Is(err, fault.ErrNotFound) {
		return nil
	}
	if err != nil || t.ProjectID == "" {
		return err
	}
	view, err := n.d.Queries.ReadForNotification(ctx, tenant, taskID)
	if err != nil {
		if refused(err) {
			slog.Default().Warn("lark notify: task unreadable as its owner; topic skipped",
				slog.String("task", taskID), slog.String("error", err.Error()))
			return nil
		}
		return err
	}
	if err = n.loadNames(ctx); err != nil {
		return err
	}
	status := topicStatus(view, n.name)
	tp, err := n.d.Store.TaskTopic(ctx, tenant, taskID)
	if errors.Is(err, fault.ErrNotFound) {
		if status == statusDone || status == statusCancel {
			return nil
		}
		return n.openTopic(ctx, t.ProjectID, n.topicsStart != nil && t.Sequence > *n.topicsStart, view, status)
	}
	if err != nil {
		return err
	}
	if closed, err := n.disbanded(ctx, tp); err != nil || closed {
		return err
	}
	before := tp.Mirrored
	if tp, err = n.mirror(ctx, tp, view); err != nil {
		return err
	}
	if status == tp.Status && tp.Mirrored == before {
		return nil
	}
	if status != tp.Status && (status == statusDone || status == statusCancel) && view.Parent != nil {
		if err = n.parentLine(ctx, view, status); err != nil {
			return err
		}
	}
	tp.Status = status
	_, err = n.refreshRoot(ctx, tp, false)
	return err
}

// openTopic posts the root card into the project's group, records the topic
// and replies the commits it does not cover. For a task new since topics
// started that is all but its task.created commit (the root card says as
// much); for an older one, none: the newest commit counts as mirrored. A
// failed send records nothing, so the next change tries again. Without a
// group (its create failed) the task waits on the group's retry.
func (n *Notifier) openTopic(ctx context.Context, projectID string, isNew bool, view taskview.View, status string) error {
	chat, ok, err := n.syncGroup(ctx, projectID)
	if err != nil {
		return err
	}
	if !ok {
		if r := n.retries[projectID]; r != nil {
			r.tasks[view.Task.ID] = true
		}
		return nil
	}
	var from commit.Commit
	if isNew {
		cs, err := n.d.Commits.List(ctx, n.c.Tenant, view.Task.ID, 0, 1)
		if err != nil {
			return err
		}
		if len(cs) > 0 && cs[0].Kind == "task.created" {
			from = cs[0]
		}
	} else if from, err = n.d.Commits.Last(ctx, n.c.Tenant, view.Task.ID); err != nil && !errors.Is(err, fault.ErrNotFound) {
		return err
	}
	in := n.rootInput(ctx, view)
	if owner := view.Task.Owner; n.isLark(owner) && !n.ownerMuted[owner] {
		in.OwnerAt = n.feishuID(owner)
	}
	root, err := n.api.sendToChat(ctx, chat.ChatID, "interactive", renderTopicRoot(in))
	if err != nil {
		n.warn("topic root send failed; retried on the next change", view.Task.ID, err)
		return ctx.Err()
	}
	tp := notify.TaskTopic{Tenant: n.c.Tenant, TaskID: view.Task.ID, ProjectID: projectID, ChatID: chat.ChatID,
		RootMessageID: root, Status: status, Mirrored: from.Sequence, RefreshedAt: n.now()}
	if err = n.d.Store.SaveTaskTopic(context.WithoutCancel(ctx), tp); err != nil {
		return err
	}
	if _, err = n.mirror(ctx, tp, view); err != nil {
		return err
	}
	if err = n.moveCards(ctx, chat, view); err != nil {
		return err
	}
	return ctx.Err()
}

// moveCards moves the action cards of a newly opened topic's task into it.
// For each group member whose recorded wait still holds, a DM card is sent
// again, now into the topic; only once that send went through is the record
// changed to name the topic card and the DM card turned static
// (noteMovedToGroup). A failed send or a storage fault leaves the DM card and
// its record as they were (the move is not retried: the DM card still
// works). A wait known but not pushed is pushed into the topic. A wait that
// changed is skipped: on the event path reconcile runs next for the task;
// on the retry path (retryGroups) there is no reconcile, which relies on
// syncEvents having reconciled every changed task earlier in the same Sync,
// so the records already match the waits (a later change brings its own
// event).
func (n *Notifier) moveCards(ctx context.Context, chat notify.ProjectChat, view taskview.View) error {
	ds, err := n.d.Store.TaskDeliveries(ctx, n.c.Tenant, view.Task.ID)
	if err != nil {
		return err
	}
	sort.Slice(ds, func(i, j int) bool { return ds[i].Subject < ds[j].Subject })
	link := n.link(view.Task.ID)
	for _, d := range ds {
		if !inGroup(chat, d.Subject) {
			continue
		}
		w, err := n.waitingFor(ctx, d.Subject, view.Task.ID)
		if err != nil {
			return err
		}
		if !w.waiting() || !w.same(d) || (w.role == taskview.ActorOwner && w.view.Position.WaitingOnSubtasks) {
			continue
		}
		if d.MessageID == "" {
			if err = n.push(ctx, d.Subject, view.Task.ID, w); err != nil {
				return err
			}
			continue
		}
		rec, err := n.sendCard(ctx, d.Subject, view.Task.ID, w)
		if err != nil {
			return err
		}
		if rec.MessageID == "" {
			continue // not moved: the DM card and its record stay valid
		}
		if err = n.record(ctx, rec); err != nil {
			return err
		}
		n.expire(ctx, d, view.Task.Title, link, noteMovedToGroup, nil)
	}
	return nil
}

// deliver sends one action card and returns its message ID ("" when the send
// failed, which is logged and not retried). A project task's card goes into
// its topic, @-ing the person, when they are in the project's group;
// otherwise (topics off, no project or topic yet, the project's group not
// created, an outsider) it goes by DM, and for an outsider the topic also gets one line "已通知 <名字> 处理".
// Only storage faults are returned, all before anything is sent.
func (n *Notifier) deliver(ctx context.Context, subject, taskID string, in cardInput) (string, error) {
	var tp notify.TaskTopic
	var member bool
	if !in.Private {
		var err error
		tp, member, err = n.cardTopic(ctx, subject, taskID)
		if err != nil {
			return "", err
		}
	}
	feishuID := n.feishuID(subject)
	if member {
		in.Mention = feishuID
		id, err := n.api.replyInThread(ctx, tp.RootMessageID, "interactive", renderCard(in))
		if err != nil {
			n.warn("topic card reply failed; not retried", taskID, err)
		}
		return id, nil
	}
	var line []byte
	if tp.RootMessageID != "" {
		line, _ = json.Marshal(obj{"zh_cn": obj{"content": []any{[]obj{{"tag": "text",
			"text": "已通知 " + n.memberName(ctx, subject) + " 处理"}}}}})
	}
	id, err := n.api.send(ctx, feishuID, renderCard(in))
	if err != nil {
		n.warn("send failed; not retried", taskID, err)
		return "", nil
	}
	if line != nil {
		if _, err = n.api.replyInThread(ctx, tp.RootMessageID, "post", line); err != nil {
			n.warn("notified line failed; not retried", taskID, err)
		}
	}
	return id, nil
}

// cardTopic is the topic of a project task's action cards (topics on and the
// topic opened), and whether the person is in its project's group.
func (n *Notifier) cardTopic(ctx context.Context, subject, taskID string) (notify.TaskTopic, bool, error) {
	if !n.c.Topics {
		return notify.TaskTopic{}, false, nil
	}
	t, err := n.d.Tasks.GetTask(ctx, n.c.Tenant, taskID)
	if errors.Is(err, fault.ErrNotFound) {
		return notify.TaskTopic{}, false, nil
	}
	if err != nil || t.ProjectID == "" {
		return notify.TaskTopic{}, false, err
	}
	tp, err := n.d.Store.TaskTopic(ctx, n.c.Tenant, taskID)
	if errors.Is(err, fault.ErrNotFound) {
		return notify.TaskTopic{}, false, nil
	}
	if err != nil {
		return notify.TaskTopic{}, false, err
	}
	chat, err := n.d.Store.ProjectChat(ctx, n.c.Tenant, tp.ProjectID)
	if errors.Is(err, fault.ErrNotFound) {
		return tp, false, nil
	}
	if err != nil {
		return notify.TaskTopic{}, false, err
	}
	return tp, inGroup(chat, subject), nil
}

// inGroup says the subject is among the group's saved (sorted) members.
func inGroup(chat notify.ProjectChat, subject string) bool {
	i := sort.SearchStrings(chat.Members, subject)
	return i < len(chat.Members) && chat.Members[i] == subject
}

// parentLine tells the parent's topic, if it has one, that a subtask ended.
func (n *Notifier) parentLine(ctx context.Context, child taskview.View, status string) error {
	ptp, err := n.d.Store.TaskTopic(ctx, n.c.Tenant, child.Parent.TaskID)
	if errors.Is(err, fault.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if closed, err := n.disbanded(ctx, ptp); err != nil || closed {
		return err
	}
	line := "子任务 [" + child.Task.Title + "] " + status
	if status == statusDone {
		line = "有子任务已完成"
		if ptp.ProjectID != "" && child.Task.ProjectID == ptp.ProjectID {
			line = "子任务「" + child.Task.Title + "」已完成"
			// The final result identifies the handler even when the last
			// timeline entry is someone else's approval.
			handler := child.Assignee
			if c := child.ResultCommit; c != nil && c.Author != "" {
				handler = c.Author
			}
			if handler != "" {
				line += "，由 " + n.name(handler) + " 处理"
			}
		}
	}
	b, _ := json.Marshal(obj{"text": line})
	if _, err = n.api.replyInThread(ctx, ptp.RootMessageID, "text", b); err != nil {
		n.warn("parent topic line failed", child.Task.ID, err)
	}
	return nil
}

// refreshRoot updates the root card from the owner's current view, at most
// once per refreshInterval unless force; a held-back refresh marks the topic
// Dirty for flushDirty. A lasting refusal from Feishu (a message over 14 days
// old) freezes the card for good; a rejected token, rate limiting and other
// failures leave it Dirty, retried no sooner than refreshInterval after the
// attempt. The topic is saved either way.
func (n *Notifier) refreshRoot(ctx context.Context, tp notify.TaskTopic, force bool) (notify.TaskTopic, error) {
	save := func() (notify.TaskTopic, error) {
		return tp, n.d.Store.SaveTaskTopic(context.WithoutCancel(ctx), tp)
	}
	closed, err := n.disbanded(ctx, tp)
	if err != nil {
		return tp, err
	}
	if tp.Frozen || closed {
		tp.Dirty = false
		return save()
	}
	now := n.now()
	if !force && now.Sub(tp.RefreshedAt) < refreshInterval {
		tp.Dirty = true
		return save()
	}
	view, err := n.d.Queries.ReadForNotification(ctx, n.c.Tenant, tp.TaskID)
	if err != nil {
		if !refused(err) {
			return tp, err
		}
		tp.Dirty = false
		return save()
	}
	if err = n.loadNames(ctx); err != nil {
		return tp, err
	}
	err = n.api.update(ctx, tp.RootMessageID, renderTopicRoot(n.rootInput(ctx, view)))
	var refusedByFeishu *apiError
	switch {
	case err == nil:
		tp.RefreshedAt, tp.Dirty = now, false
	case errors.As(err, &refusedByFeishu) && refusedByFeishu.lasting():
		n.warn("topic root refused; no longer refreshed", tp.TaskID, err)
		tp.Frozen, tp.Dirty = true, false
	default:
		// The attempt counts as a refresh for spacing: flushDirty retries
		// it refreshInterval later, not on every poll.
		n.warn("topic root update failed; retried later", tp.TaskID, err)
		tp.RefreshedAt, tp.Dirty = now, true
	}
	return save()
}

// flushDirty refreshes the root cards held back at least refreshInterval ago.
func (n *Notifier) flushDirty(ctx context.Context) error {
	dirty, err := n.d.Store.DirtyTopics(ctx, n.c.Tenant)
	if err != nil {
		return err
	}
	now := n.now()
	for _, tp := range dirty {
		if now.Sub(tp.RefreshedAt) < refreshInterval {
			continue
		}
		if _, err = n.refreshRoot(ctx, tp, true); err != nil {
			return err
		}
	}
	return nil
}

// rootInput is what the root card shows for the owner's view of the task.
func (n *Notifier) rootInput(ctx context.Context, v taskview.View) topicInput {
	in := topicInput{TaskID: v.Task.ID, Title: v.Task.Title, Link: n.link(v.Task.ID),
		Status: topicStatus(v, n.name), Owner: n.name(v.Task.Owner), Goal: v.Task.Goal, Hint: replyHint(n.c.Replies)}
	if v.Wait != nil && n.d.Waits != nil {
		in.WaitRevision = strconv.FormatInt(v.WaitVersion, 10)
	}
	if v.Assignee != "" {
		in.Assignee = n.name(v.Assignee)
	}
	if v.Parent != nil {
		in.Parent, in.ParentLink = v.Parent.Title, n.link(v.Parent.TaskID)
	}
	if len(v.Commits) > 0 {
		c := v.Commits[len(v.Commits)-1]
		line, _ := replyLine(c, n.name(c.Author))
		in.Latest, _, _ = strings.Cut(line, "\n")
		in.LatestAt = c.CreatedAt
	}
	if v.Assignee != "" && n.isLark(v.Assignee) {
		if v.Position.Status == flow.PhaseActive && v.NextActor == taskview.ActorAssignee && !n.agents[v.Assignee] {
			in.Agents = n.agentsOf(ctx, v.Assignee)
		}
	}
	return in
}

// loadNames reads the active members and their display names once per Sync.
func (n *Notifier) loadNames(ctx context.Context) error {
	if n.names != nil {
		return nil
	}
	members, err := n.d.Members.ListActiveMembers(ctx, n.c.Tenant, az.MemberQuery{})
	if err != nil {
		return err
	}
	n.names, n.active, n.agents = map[string]string{}, map[string]bool{}, map[string]bool{}
	n.ownerMuted = map[string]bool{}
	for _, m := range members {
		n.ownerMuted[m.Subject] = m.LarkOwnerMuted
		n.active[m.Subject] = true
		n.agents[m.Subject] = m.Kind == "agent"
		if m.Name != "" {
			n.names[m.Subject] = m.Name
		}
	}
	for _, m := range members {
		if m.Kind == "agent" && m.OwnerID != "" {
			n.names[m.Subject] = n.name(m.Subject) + "（" + n.name(m.OwnerID) + "）"
		}
	}
	return nil
}

// name is the subject's display name, or the subject itself.
func (n *Notifier) name(subject string) string {
	if v, ok := n.names[subject]; ok {
		return v
	}
	return subject
}

func (n *Notifier) warn(msg, about string, err error) {
	slog.Default().Warn("lark notify: "+msg, slog.String("about", about), slog.String("error", err.Error()))
}

// sleepCtx waits d or until ctx ends.
func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
