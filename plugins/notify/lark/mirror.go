package lark

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/notify"
	"github.com/lengzhao/taskloom/cap/plan"
	"github.com/lengzhao/taskloom/cap/taskview"
)

const commitBatch = 100

// replyBackoff is the wait before each retry of a failed reply.
var replyBackoff = []time.Duration{1 * time.Second, 4 * time.Second, 16 * time.Second}

// topicMirror only reads the timeline, sends replies and saves progress.
type topicMirror struct {
	details  func(commit.Commit) []obj
	tenant   string
	commits  commit.Reader
	files    TaskFiles
	save     func(context.Context, notify.TaskTopic) error
	fromChat func(context.Context, string, string) (bool, error)
	name     func(string) string
	reply    func(context.Context, notify.TaskTopic, string, []byte, bool) (bool, error)
}

func (n *Notifier) mirror(ctx context.Context, tp notify.TaskTopic, view taskview.View) (notify.TaskTopic, error) {
	quiet, err := n.quietOf(ctx, tp, view)
	if err != nil {
		return tp, err
	}
	m := topicMirror{
		tenant: n.c.Tenant, commits: n.d.Commits, files: n.d.Files,
		save: n.d.Store.SaveTaskTopic, fromChat: n.chat.FromChat,
		name: n.name, reply: n.reply,
		details: func(c commit.Commit) []obj { return n.replyDetails(ctx, tp.ProjectID, view, c) },
	}
	return m.run(ctx, tp, n.link(tp.TaskID), quiet)
}

// run replies every commit after tp.Mirrored into the topic in order,
// saving the topic after each; a quiet commit (see quietOf, judged from the
// owner's current view) only counts as mirrored. A reply given up on is skipped and announced
// before the next reply that goes through; a commit whose announcement cannot
// be sent is skipped too, so the count never lands after it. Once one reply
// of this pass is given up, the rest are tried once each without backoff, so
// an outage costs one backoff sequence per pass, not one per commit.
func (m topicMirror) run(ctx context.Context, tp notify.TaskTopic, link string, quiet func(commit.Commit) bool) (notify.TaskTopic, error) {
	retry := true
	var fileNames map[string]string // read when the first commit with files comes
	for {
		cs, err := m.commits.List(ctx, m.tenant, tp.TaskID, tp.Mirrored, commitBatch)
		if err != nil {
			return tp, err
		}
		for _, c := range cs {
			if err = ctx.Err(); err != nil {
				return tp, err
			}
			// A commit written from a chat message is in the chat already.
			echo, err := m.fromChat(ctx, tp.TaskID, c.ID)
			if err != nil {
				return tp, err
			}
			if echo || quiet(c) {
				tp.Mirrored = c.Sequence
				if err = m.save(context.WithoutCancel(ctx), tp); err != nil {
					return tp, err
				}
				continue
			}
			sent, cerr := true, error(nil)
			if tp.Skipped > 0 {
				b, _ := json.Marshal(obj{"text": "有 " + strconv.Itoa(tp.Skipped) + " 条动态未能同步，请打开任务查看"})
				if sent, cerr = m.reply(ctx, tp, "text", b, retry); sent {
					tp.Skipped = 0
				}
			}
			if sent && cerr == nil && len(c.Files) > 0 && fileNames == nil {
				if fileNames, err = m.fileNames(ctx, tp.TaskID); err != nil {
					return tp, err
				}
			}
			if sent && cerr == nil {
				var files []string
				for _, id := range c.Files {
					files = append(files, cmp.Or(fileNames[id], id))
				}
				msgType, content := replyText(c, m.name(c.Author), link, files, m.details(c)...)
				sent, cerr = m.reply(ctx, tp, msgType, content, retry)
			}
			if !sent {
				tp.Skipped++
				retry = false
			}
			tp.Mirrored = c.Sequence
			if err = m.save(context.WithoutCancel(ctx), tp); err != nil {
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

// quietOf suppresses a separate topic reply for a question or
// human result that its addressee or reviewer gets an action card for in this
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
		case "question":
			for _, q := range view.Questions {
				if q.CommitID == c.ID {
					first := questionFor(view, q.Addressee)
					return first != nil && first.ID == q.ID && carded(q.Addressee, q.Asker)
				}
			}
		case "result":
			// An Agent's result is a standalone topic reply even when the
			// reviewer also gets a card. Use attribution at submission time.
			return c.OwnerID == "" && view.NextActor == taskview.ActorReviewer && view.Review != nil && resultOf(view) == c.ID &&
				carded(view.Review.Reviewer, c.Author)
		}
		return false
	}, nil
}

// fileNames maps the task's file IDs to their names. The empty viewer sees
// the files some commit references, which are all a commit can list.
func (m topicMirror) fileNames(ctx context.Context, taskID string) (map[string]string, error) {
	fs, err := m.files.ListFiles(ctx, m.tenant, taskID, "")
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

func (n *Notifier) replyDetails(ctx context.Context, project string, v taskview.View, c commit.Commit) []obj {
	switch c.Kind {
	case "wait.set":
		return n.waitDetails(ctx, project, v, c)
	case plan.KindChanged:
		id, ok := strings.CutPrefix(c.Body, plan.ChildAddedPrefix)
		if !ok || id == "" || project == "" {
			return nil
		}
		// Only enrich a direct child visible to the parent owner and in
		// the topic's project. The timeline stores no assignment snapshot.
		for _, child := range v.Children {
			if child.TaskID != id {
				continue
			}
			view, err := n.d.Queries.ReadForNotification(ctx, n.c.Tenant, id)
			if err != nil || view.Task.ProjectID != project {
				return nil
			}
			assignee := "未分配"
			if view.Assignee != "" {
				assignee = n.name(view.Assignee)
			}
			return []obj{{"tag": "text", "text": "「" + child.Title + "」 → " + assignee}}
		}
	}
	return nil
}

// Wait targets are replaceable. Never attach a newer wait to an older
// timeline entry. Legacy waits have no stable link.
func (n *Notifier) waitDetails(ctx context.Context, project string, v taskview.View, c commit.Commit) []obj {
	w := v.Wait
	open := obj{"tag": "a", "text": "查看任务", "href": n.link(v.Task.ID)}
	if w == nil || w.CommitID == "" || w.CommitID != c.ID {
		return []obj{{"tag": "text", "text": "\n"}, open}
	}
	nodes := []obj{{"tag": "text", "text": "\n等待以下任务："}}
	hidden := w.Hidden
	// The owner's view may include tasks outside the audience of this topic.
	for i, id := range w.Tasks {
		if i >= 10 {
			hidden += len(w.Tasks) - i
			break
		}
		t, err := n.d.Tasks.GetTask(ctx, n.c.Tenant, id)
		if err != nil || project == "" || t.ProjectID != project {
			hidden++
			continue
		}
		nodes = append(nodes, obj{"tag": "text", "text": "\n• "}, obj{"tag": "a", "text": "#" + id + " " + truncate(t.Title, 100), "href": n.link(id)})
	}
	if hidden > 0 {
		nodes = append(nodes, obj{"tag": "text", "text": "\n另有 " + strconv.Itoa(hidden) + " 个任务未在群内展示。"}, open)
	}
	return append(nodes, obj{"tag": "text", "text": "\n所有依赖任务完成或任一被取消时，系统会自动解除等待。"})
}
