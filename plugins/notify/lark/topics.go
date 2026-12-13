package lark

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/catalog"
	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/notify"
	"github.com/lengzhao/taskloom/cap/taskview"
)

const (
	// refreshInterval is the least time between two updates of one root card.
	refreshInterval = 10 * time.Second
	// feishuIDBatch bounds the user IDs of one create-chat or member request.
	feishuIDBatch = 50
	commitBatch   = 100
	statusDone    = "已完成"
	statusCancel  = "已取消"
	// noteMovedToGroup is the note left on a DM card moved into a topic.
	noteMovedToGroup = "已移到项目群"
)

// groupRetryMin is the wait before retrying a failed group create; each
// further failure doubles it, up to groupRetryMax.
const (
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

// replyBackoff is the wait before each retry of a failed reply.
var replyBackoff = []time.Duration{1 * time.Second, 4 * time.Second, 16 * time.Second}

// syncGroup makes the project's topic group match the project: created on
// first use, then its name and members (the active Feishu people among the
// owner and members) kept in line. ok says the group exists; a Feishu failure is
// logged and returns ok false (or the group as far as it got), never an error.
func (n *Notifier) syncGroup(ctx context.Context, projectID string) (notify.ProjectChat, bool, error) {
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
	view, err := n.read(ctx, t.Owner, taskID)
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
	root, err := n.api.sendToChat(ctx, chat.ChatID, "interactive", renderTopicRoot(n.rootInput(view)))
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
	b, _ := json.Marshal(obj{"text": "子任务 [" + child.Task.Title + "] " + status})
	if _, err = n.api.replyInThread(ctx, ptp.RootMessageID, "text", b); err != nil {
		n.warn("parent topic line failed", child.Task.ID, err)
	}
	return nil
}

// mirror replies every commit after tp.Mirrored into the topic in order,
// saving the topic after each; a quiet commit (see quietOf, judged from the
// owner's current view) only counts as mirrored. A reply given up on is skipped and announced
// before the next reply that goes through; a commit whose announcement cannot
// be sent is skipped too, so the count never lands after it. Once one reply
// of this pass is given up, the rest are tried once each without backoff, so
// an outage costs one backoff sequence per pass, not one per commit.
func (n *Notifier) mirror(ctx context.Context, tp notify.TaskTopic, view taskview.View) (notify.TaskTopic, error) {
	link := n.link(tp.TaskID)
	quiet, err := n.quietOf(ctx, tp, view)
	if err != nil {
		return tp, err
	}
	retry := true
	var fileNames map[string]string // read when the first commit with files comes
	for {
		cs, err := n.d.Commits.List(ctx, n.c.Tenant, tp.TaskID, tp.Mirrored, commitBatch)
		if err != nil {
			return tp, err
		}
		for _, c := range cs {
			if err = ctx.Err(); err != nil {
				return tp, err
			}
			// A commit written from a chat message is in the chat already.
			echo, err := n.chat.FromChat(ctx, tp.TaskID, c.ID)
			if err != nil {
				return tp, err
			}
			if echo || quiet(c) {
				tp.Mirrored = c.Sequence
				if err = n.d.Store.SaveTaskTopic(context.WithoutCancel(ctx), tp); err != nil {
					return tp, err
				}
				continue
			}
			sent, cerr := true, error(nil)
			if tp.Skipped > 0 {
				b, _ := json.Marshal(obj{"text": "有 " + strconv.Itoa(tp.Skipped) + " 条动态未能同步，请打开任务查看"})
				if sent, cerr = n.reply(ctx, tp, "text", b, retry); sent {
					tp.Skipped = 0
				}
			}
			if sent && cerr == nil && len(c.Files) > 0 && fileNames == nil {
				if fileNames, err = n.fileNames(ctx, tp.TaskID); err != nil {
					return tp, err
				}
			}
			if sent && cerr == nil {
				var files []string
				for _, id := range c.Files {
					files = append(files, cmp.Or(fileNames[id], id))
				}
				msgType, content := replyText(c, n.name(c.Author), link, files)
				sent, cerr = n.reply(ctx, tp, msgType, content, retry)
			}
			if !sent {
				tp.Skipped++
				retry = false
			}
			tp.Mirrored = c.Sequence
			if err = n.d.Store.SaveTaskTopic(context.WithoutCancel(ctx), tp); err != nil {
				return tp, err
			}
			if cerr != nil {
				return tp, cerr
			}
		}
		if len(cs) < commitBatch {
			return tp, nil
		}
	}
}

// quietOf says which commits are not replied into the topic: an Agent's
// comment, which only the root card's 最新 line shows, and a question or
// result that its addressee or reviewer gets an action card for in this
// topic, which says the same and @s them. A card goes to an active Feishu
// member of the project's group who did not write the commit, for the first
// open question to them or the result under review now (see waitOf and
// ownAction); anything else is replied as before.
func (n *Notifier) quietOf(ctx context.Context, tp notify.TaskTopic, view taskview.View) (func(commit.Commit) bool, error) {
	chat, err := n.d.Store.ProjectChat(ctx, n.c.Tenant, tp.ProjectID)
	if err != nil && !errors.Is(err, fault.ErrNotFound) {
		return nil, err
	}
	if err = n.loadNames(ctx); err != nil {
		return nil, err
	}
	carded := func(subject, author string) bool {
		return subject != author && n.isLark(subject) && n.active[subject] && inGroup(chat, subject)
	}
	return func(c commit.Commit) bool {
		switch c.Kind {
		case "comment":
			return n.agents[c.Author]
		case "question":
			for _, q := range view.Questions {
				if q.CommitID == c.ID {
					first := questionFor(view, q.Addressee)
					return first != nil && first.ID == q.ID && carded(q.Addressee, q.Asker)
				}
			}
		case "result":
			return view.NextActor == taskview.ActorReviewer && view.Review != nil && resultOf(view) == c.ID &&
				carded(view.Review.Reviewer, c.Author)
		}
		return false
	}, nil
}

// fileNames maps the task's file IDs to their names. The empty viewer sees
// the files some commit references, which are all a commit can list.
func (n *Notifier) fileNames(ctx context.Context, taskID string) (map[string]string, error) {
	fs, err := n.d.Files.ListFiles(ctx, n.c.Tenant, taskID, "")
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(fs))
	for _, f := range fs {
		out[f.ID] = f.Name
	}
	return out, nil
}

// reply sends one reply into the topic. With retry, a refused or failed
// request is tried again after 1s, 4s and 16s; without, it is tried once. A
// timeout is not retried: the reply may have arrived. A cancelled ctx returns
// its error; whether that reply arrived is unknown, and it counts as not sent
// (a missed reply beats a duplicate).
func (n *Notifier) reply(ctx context.Context, tp notify.TaskTopic, msgType string, content []byte, retry bool) (bool, error) {
	for i := 0; ; i++ {
		_, err := n.api.replyInThread(ctx, tp.RootMessageID, msgType, content)
		if err == nil {
			return true, nil
		}
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if !retry || timedOut(err) || i == len(replyBackoff) {
			n.warn("topic reply given up", tp.TaskID, err)
			return false, nil
		}
		if err = n.sleep(ctx, replyBackoff[i]); err != nil {
			return false, err
		}
	}
}

func timedOut(err error) bool {
	var ne net.Error
	return errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout())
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
	if tp.Frozen {
		tp.Dirty = false
		return save()
	}
	now := n.now()
	if !force && now.Sub(tp.RefreshedAt) < refreshInterval {
		tp.Dirty = true
		return save()
	}
	t, err := n.d.Tasks.GetTask(ctx, n.c.Tenant, tp.TaskID)
	if err != nil {
		if !errors.Is(err, fault.ErrNotFound) {
			return tp, err
		}
		tp.Dirty = false
		return save()
	}
	view, err := n.read(ctx, t.Owner, tp.TaskID)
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
	err = n.api.update(ctx, tp.RootMessageID, renderTopicRoot(n.rootInput(view)))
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
func (n *Notifier) rootInput(v taskview.View) topicInput {
	in := topicInput{TaskID: v.Task.ID, Title: v.Task.Title, Link: n.link(v.Task.ID),
		Status: topicStatus(v, n.name), Owner: n.name(v.Task.Owner), Goal: v.Task.Goal, Hint: replyHint(n.c.Replies)}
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
	if n.isLark(v.Task.Owner) {
		in.OwnerAt = n.feishuID(v.Task.Owner)
	}
	if v.Assignee != "" && n.isLark(v.Assignee) {
		in.AssigneeAt = n.feishuID(v.Assignee)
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
	for _, m := range members {
		n.active[m.Subject] = true
		n.agents[m.Subject] = m.Kind == "agent"
		if m.Name != "" {
			n.names[m.Subject] = m.Name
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
