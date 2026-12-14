package lark

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/lengzhao/taskloom/cap/catalog"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/notify"
)

// groupRetryMin is the wait before retrying a failed group create; each
// further failure doubles it, up to groupRetryMax.
const (
	feishuIDBatch = 50
	groupRetryMin = time.Minute
	groupRetryMax = 30 * time.Minute
)

// groupRetry is a project whose topic group could not be created: no
// attempt before next; wait is the last wait. tasks are the project's tasks
// whose topic waits on the group (their cards go by DM meanwhile).
type groupRetry struct {
	next  time.Time
	wait  time.Duration
	tasks map[string]bool
}

// syncGroup makes the project's topic group match the project: created on
// first use, then its name and members (the active Feishu people among the
// owner and members) kept in line. ok says the group exists; a Feishu failure is
// logged and returns ok false (or the group as far as it got), never an error.
func (n *Notifier) syncGroup(ctx context.Context, projectID string) (notify.ProjectChat, bool, error) {
	n.groupMu.Lock()
	defer n.groupMu.Unlock()
	tenant := n.c.Tenant
	p, err := n.d.Projects.GetProject(ctx, tenant, projectID)
	if errors.Is(err, fault.ErrNotFound) {
		return notify.ProjectChat{}, false, nil
	}
	if err != nil {
		return notify.ProjectChat{}, false, err
	}
	if err = n.loadNames(ctx); err != nil {
		return notify.ProjectChat{}, false, err
	}
	p.Name = "[TL] " + strings.TrimPrefix(p.Name, "[TL] ")
	want := n.groupMembers(p)
	chat, err := n.d.Store.ProjectChat(ctx, tenant, projectID)
	switch {
	case errors.Is(err, fault.ErrNotFound):
		if r := n.retries[projectID]; r != nil && n.now().Before(r.next) {
			return notify.ProjectChat{}, false, nil // not yet: no attempt, no log
		}
		return n.createGroup(ctx, p, want)
	case err != nil:
		return notify.ProjectChat{}, false, err
	}
	if chat.ChatID == "" {
		return chat, false, nil
	}
	changed := false
	if chat.Name != p.Name {
		if err := n.api.renameChat(ctx, chat.ChatID, p.Name); err != nil {
			n.warn("chat rename failed", chat.ChatID, err)
		} else {
			chat.Name, changed = p.Name, true
		}
	}
	// A saved member Feishu cannot be named to (see isLark) is dropped
	// without a Feishu call: removing it would send its old ID as the
	// configured type and be refused on every sync, and the same person is
	// likely in the group under their new identity.
	var kept, dropped []string
	for _, m := range chat.Members {
		if n.isLark(m) {
			kept = append(kept, m)
		} else {
			dropped = append(dropped, m)
		}
	}
	if len(dropped) > 0 {
		slog.Default().Warn("lark notify: unaddressable group members dropped without a Feishu call",
			slog.String("chat", chat.ChatID), slog.String("idType", n.c.IDType), slog.Any("subjects", dropped))
		chat.Members, changed = kept, true
	}
	have := map[string]bool{}
	for _, m := range chat.Members {
		have[m] = true
	}
	var add, remove []string
	for _, m := range want {
		if !have[m] {
			add = append(add, m)
		}
		delete(have, m)
	}
	remove = sorted(have)
	in := map[string]bool{}
	for _, m := range chat.Members {
		in[m] = true
	}
	for _, m := range n.changeMembers(ctx, chat.ChatID, add, n.api.addMembers) {
		in[m], changed = true, true
	}
	for _, m := range n.changeMembers(ctx, chat.ChatID, remove, n.api.removeMembers) {
		delete(in, m)
		changed = true
	}
	if !changed {
		return chat, true, nil
	}
	chat.Members = sorted(in)
	return chat, true, n.d.Store.SaveProjectChat(context.WithoutCancel(ctx), chat)
}

// createGroup creates the project's topic group with the first batch of
// members, adds the rest batch by batch and records who got in. A failure
// is logged once and spaces the next attempt (see groupRetry); a success
// makes a pending retry due, so retryGroups opens the waiting topics.
func (n *Notifier) createGroup(ctx context.Context, p catalog.Project, want []string) (notify.ProjectChat, bool, error) {
	first := want[:min(len(want), feishuIDBatch)]
	chatID, err := n.api.createChat(ctx, p.Name, p.Description, n.feishuIDs(first))
	r := n.retries[p.ID]
	if err != nil {
		if r == nil {
			r = &groupRetry{tasks: map[string]bool{}}
			n.retries[p.ID] = r
		}
		r.wait = min(max(r.wait*2, groupRetryMin), groupRetryMax)
		r.next = n.now().Add(r.wait)
		n.warn("chat create failed; cards go by DM, retried in "+r.wait.String(), p.ID, err)
		return notify.ProjectChat{}, false, nil
	}
	if r != nil {
		r.next = time.Time{}
	}
	members := append([]string{}, first...)
	members = append(members, n.changeMembers(ctx, chatID, want[len(first):], n.api.addMembers)...)
	sort.Strings(members)
	chat := notify.ProjectChat{Tenant: n.c.Tenant, ProjectID: p.ID, ChatID: chatID, Name: p.Name, Members: members}
	return chat, true, n.d.Store.SaveProjectChat(context.WithoutCancel(ctx), chat)
}

// changeMembers adds or removes subjects in batches and returns those whose
// batch Feishu accepted.
func (n *Notifier) changeMembers(ctx context.Context, chatID string, subjects []string,
	call func(context.Context, string, []string) error) []string {
	var done []string
	for len(subjects) > 0 {
		batch := subjects[:min(len(subjects), feishuIDBatch)]
		subjects = subjects[len(batch):]
		if err := call(ctx, chatID, n.feishuIDs(batch)); err != nil {
			n.warn("chat members change failed", chatID, err)
			continue
		}
		done = append(done, batch...)
	}
	return done
}

// groupMembers are the project's owner and members who sign in through
// Feishu and are active tenant members (loadNames first), sorted: Agents,
// other subjects and deactivated people are not in the group.
func (n *Notifier) groupMembers(p catalog.Project) []string {
	set := map[string]bool{}
	for _, s := range append([]string{p.Owner}, p.Members...) {
		if n.isLark(s) && n.active[s] {
			set[s] = true
		}
	}
	return sorted(set)
}

// feishuIDs strips the provider prefix: the Feishu ID (of the configured
// idType) of each subject.
func (n *Notifier) feishuIDs(subjects []string) []string {
	out := make([]string, 0, len(subjects))
	for _, s := range subjects {
		out = append(out, n.feishuID(s))
	}
	return out
}

func (n *Notifier) feishuID(subject string) string {
	return strings.TrimPrefix(subject, n.c.Provider+":")
}

// retryGroups retries the due group creates without waiting for an event;
// once a group exists it opens the topics that waited on it (moving their
// DM cards in). The first call after start also finds the need again from
// the delivery records (seedRetries), so a restart loses no retry for a task
// that has a card. Only storage errors are returned.
func (n *Notifier) retryGroups(ctx context.Context) error {
	if !n.retriesSeeded {
		if err := n.seedRetries(ctx); err != nil {
			return err
		}
		n.retriesSeeded = true
	}
	now := n.now()
	for _, id := range sortedKeys(n.retries) {
		r := n.retries[id]
		if now.Before(r.next) {
			continue
		}
		_, ok, err := n.syncGroup(ctx, id)
		if err != nil {
			return err
		}
		if !ok {
			if !r.next.After(now) {
				delete(n.retries, id) // not attempted: the project is gone
			}
			continue
		}
		for _, taskID := range sorted(r.tasks) {
			if err = n.topic(ctx, taskID); err != nil {
				return err
			}
			delete(r.tasks, taskID)
		}
		delete(n.retries, id)
	}
	return nil
}

// seedRetries marks as due every project without a group that has a task
// with a card sent (a delivery record naming a message) and no topic: its
// card went by DM because the group was missing. A task with only waits
// known but not pushed is left out, so the baseline's backlog is never
// pushed. It reads only existing records; nothing new is stored.
func (n *Notifier) seedRetries(ctx context.Context) error {
	ids, err := n.d.Store.DeliveryTasks(ctx, n.c.Tenant)
	if err != nil {
		return err
	}
	for _, id := range ids {
		t, err := n.d.Tasks.GetTask(ctx, n.c.Tenant, id)
		if errors.Is(err, fault.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if t.ProjectID == "" {
			continue
		}
		if _, err = n.d.Store.TaskTopic(ctx, n.c.Tenant, id); !errors.Is(err, fault.ErrNotFound) {
			if err != nil {
				return err
			}
			continue
		}
		if _, err = n.d.Store.ProjectChat(ctx, n.c.Tenant, t.ProjectID); !errors.Is(err, fault.ErrNotFound) {
			if err != nil {
				return err
			}
			continue
		}
		ds, err := n.d.Store.TaskDeliveries(ctx, n.c.Tenant, id)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(ds, func(d notify.Delivery) bool { return d.MessageID != "" }) {
			continue // only waits known but not pushed (the baseline's backlog)
		}
		r := n.retries[t.ProjectID]
		if r == nil {
			r = &groupRetry{tasks: map[string]bool{}}
			n.retries[t.ProjectID] = r
		}
		r.tasks[id] = true
	}
	return nil
}

func sortedKeys(m map[string]*groupRetry) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
