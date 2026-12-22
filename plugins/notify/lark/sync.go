package lark

import (
	"context"
	"errors"
	"sort"
	"strings"

	az "github.com/lengzhao/taskloom/cap/authorization"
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
			case record.EventOwnerReminder:
				if !e.Superseded {
					if err := n.remindOwner(ctx, e); err != nil {
						return err
					}
				}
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

// isLark says the subject is a Feishu member Taskloom can name to Feishu:
// it carries the provider prefix and, under idType open_id, an open_id
// ("ou_..."). A lark:<user_id> identity left from before a switch to open_id
// gets no cards and is in no group.
func (n *Notifier) isLark(subject string) bool {
	return strings.HasPrefix(subject, n.c.Provider+":") && len(subject) > len(n.c.Provider)+1 &&
		(n.c.IDType != "open_id" || strings.HasPrefix(n.feishuID(subject), "ou_"))
}

func (n *Notifier) link(taskID string) string { return n.c.AppURL + "#/task/" + taskID }

func sorted(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
