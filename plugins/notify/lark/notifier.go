package lark

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/lengzhao/pluginkit"
	"github.com/lengzhao/taskloom/cap/acceptance"
	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/catalog"
	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/directory"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/file"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/notify"
	"github.com/lengzhao/taskloom/cap/question"
	"github.com/lengzhao/taskloom/cap/record"
	"github.com/lengzhao/taskloom/cap/security"
	"github.com/lengzhao/taskloom/cap/task"
	"github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/cap/taskview"
	"github.com/lengzhao/taskloom/runtime/chat"
)

// maxBackoff bounds the poll interval after failed syncs and the wait before
// restarting the long connection, whose first wait is wsBackoff.
const (
	maxBackoff = 60 * time.Second
	wsBackoff  = time.Second
)

// Viewer reuses the workspace administrator check for the group managed by
// this notifier. It is optional for older notification-only configurations.
type Viewer interface {
	Viewer(context.Context, string) (directory.Viewer, error)
}

type WaitEditor interface {
	Wait(context.Context, string, string, taskcommand.WaitEdit) error
}

// Private commands use the same verified sender and inbound connection.
// Keep owner queries separate from the three permitted security commands.
type AgentProfiles interface {
	CreateOwnAgentProfile(ctx context.Context, token, key, owner string, profile security.AgentProfile) (string, error)
	SetDescription(ctx context.Context, token, key, subject, value string, version int64) error
	SetPrompt(ctx context.Context, token, key, subject, value string, version int64) error
}
type AgentDirectory interface {
	OwnAgents(context.Context, string) ([]az.DirectoryMember, error)
	AgentPrompt(context.Context, string, string) (az.AgentPrompt, error)
}

// NotificationQueries adds an owner-only read for background notifications.
type NotificationQueries interface {
	taskview.Queries
	ReadForNotification(context.Context, string, string) (taskview.View, error)
}

// Deps are the capabilities the notifier reads and acts through.
// Responsibilities include following events, reading as a person (vouch + queries), finding
// Feishu members and their Agents, the task owner to start from, the dedup
// store, the three commands a card button may run (used by the callback
// route), for topics the project catalog, commit timeline and the names of
// the files its commits attach, and for replies the comment command.
// Projects, Commits and Files are read-only facts; they are not a second notifier:
// the group, topic and action cards share one cursor, one client and one
// callback (topics design section 9), so they stay in this plugin's Deps.
// Comments writes replies like the card buttons' commands, and replies arrive
// on the same Feishu connection, which spreads one app's events over its
// connections, so a second plugin would see only some of them (chat replies
// design section 9). Viewer authorizes disbanding through this same client
// and store, serialized with group sync to avoid restoring stale bindings.
type Deps struct {
	// Direct forms share the authenticated callback and connection. Keep
	// creation and authorized project reads separate from comment writes.
	TaskCreator    TaskCreator    `json:"taskCreator"`
	ProjectList    ProjectList    `json:"projectList"`
	AgentProfiles  AgentProfiles  `json:"agentProfiles"`
	AgentDirectory AgentDirectory `json:"agentDirectory"`
	// Optional like chat replies. Card controls share the normal command path.
	Waits      WaitEditor            `json:"waits"`
	Viewer     Viewer                `json:"viewer"`
	Events     record.EventReader    `json:"events"`
	Vouch      identity.Voucher      `json:"vouch"`
	Members    Directory             `json:"members"`
	Tasks      TaskFacts             `json:"tasks"`
	Queries    NotificationQueries   `json:"queries"`
	Store      notify.Store          `json:"store"`
	Executions execution.Commands    `json:"executions"`
	Reviews    acceptance.Commands   `json:"reviews"`
	Questions  question.Commands     `json:"questions"`
	Projects   catalog.ProjectReader `json:"projects"`
	Commits    commit.Reader         `json:"commits"`
	Files      TaskFiles             `json:"files"`
	Comments   chat.Commenter        `json:"comments"`
}

// TaskFiles lists a task's files, for the names of a mirrored commit's
// attachments (topics only).
type TaskFiles interface {
	ListFiles(ctx context.Context, tenant, taskID, viewer string) ([]file.File, error)
}

// Directory finds the Feishu members and, for the card's buttons, each
// person's own active Agents.
type Directory interface {
	ListActiveMembers(ctx context.Context, tenant string, q az.MemberQuery) ([]az.MemberOption, error)
	az.AgentLister
}

// TaskFacts is what the notifier reads about a task before reading as anyone:
// its owner and title, who made its current assignment (an assignment writes
// no commit, so this is how a self-assignment is told apart), who explicitly
// added a participant (so only an invitation is announced), and, for a card
// that turns static, the question or result it was about and the commits
// holding their text (the card keeps what it asked and says how it ended).
type TaskFacts interface {
	task.Reader
	AssignedBy(ctx context.Context, tenant, taskID string) (string, error)
	az.Inviter
	GetQuestion(ctx context.Context, tenant, taskID, id string) (question.Question, error)
	commit.Lookup
}

// Notifier follows one tenant's change events and pushes a Lark card to each
// Feishu member a task starts waiting on, and a one-time note to each one
// someone else explicitly adds as a participant. It owns its poll loop.
type Notifier struct {
	c   Config
	d   Deps
	api *client
	// names, active and agents cache the active members' display names,
	// subjects and which are Agents for one Sync (topics only); sleep and now
	// are the backoff wait (replies, long connection restarts) and the clock,
	// replaced in tests.
	names          map[string]string
	ownerMuted     map[string]bool
	active, agents map[string]bool
	// topicsStart is the recorded sequence topics started from (nil until
	// the first Sync with topics on reads it).
	topicsStart *int64
	// retries are the projects whose group create failed, by project ID;
	// retriesSeeded says retryGroups has found them again since start.
	// Only Sync (the poll loop) touches them.
	retries       map[string]*groupRetry
	retriesSeeded bool
	sleep         func(context.Context, time.Duration) error
	now           func() time.Time
	// startWS runs the long connection until ctx ends (callbackMode
	// "websocket"); tests replace it.
	startWS func(context.Context) error
	// opWarnAt is when a click without operator ID was last logged; the
	// callback runs beside Sync, hence its own lock.
	opWarnMu sync.Mutex
	opWarnAt time.Time
	// chat handles card clicks and replies; bot is this app's open_id, read
	// once by the first reply that needs it.
	chat  *chat.Handler
	botMu sync.Mutex
	bot   string

	groupMu sync.Mutex // serialize disband with group creation and membership writes
	mu      sync.Mutex
	started bool
	stopped bool
	cancel  context.CancelFunc
	done    chan struct{}
}

func init() { pluginkit.Register("notify/lark", New) }

func New(c Config, d Deps) (*Notifier, error) {
	c.SetDefaults()
	if err := c.Validate(); err != nil {
		return nil, err
	}
	if (d.TaskCreator == nil) != (d.ProjectList == nil) || (d.TaskCreator != nil && d.Viewer == nil) {
		return nil, errors.New("notify/lark: direct task creation requires taskCreator, projectList and viewer")
	}
	if (d.AgentProfiles == nil) != (d.AgentDirectory == nil) {
		return nil, errors.New("agentProfiles and agentDirectory must be configured together")
	}
	if d.Events == nil || d.Vouch == nil || d.Members == nil || d.Tasks == nil || d.Queries == nil ||
		d.Store == nil || d.Executions == nil || d.Reviews == nil || d.Questions == nil {
		return nil, errors.New("notify/lark: events, vouch, members, tasks, queries, store, executions, reviews and questions are required")
	}
	if c.Topics && (d.Projects == nil || d.Commits == nil || d.Files == nil) {
		return nil, errors.New("notify/lark: projects, commits and files are required when topics is on")
	}
	if c.Replies != chat.RepliesOff && (d.Comments == nil || d.Commits == nil) {
		return nil, errors.New("notify/lark: comments and commits are required when replies is on")
	}
	n := &Notifier{c: c, d: d, api: newClient(c.APIBase, c.AppID, c.AppSecret, c.IDType, nil), done: make(chan struct{}),
		sleep: sleepCtx, now: time.Now}
	n.retries = map[string]*groupRetry{}
	n.startWS = n.runWS
	n.chat = &chat.Handler{Channel: via, Tenant: c.Tenant, Provider: c.Provider, Via: via, Replies: c.Replies,
		D: chat.Deps{Store: d.Store, Vouch: d.Vouch, Executions: d.Executions, Reviews: d.Reviews, Questions: d.Questions,
			Comments: d.Comments, Queries: d.Queries, Commits: d.Commits},
		Port: port{api: n.api}, Name: n.memberName, StillWaiting: n.stillWaiting}
	return n, nil
}

// Run syncs at once, then every PollSeconds, backing off up to a minute while
// syncs fail. It returns nil when ctx is cancelled or Stop is called, and
// for nothing else.
func (n *Notifier) Run(parent context.Context) error {
	n.mu.Lock()
	if n.started {
		n.mu.Unlock()
		return errors.New("notify/lark: already started")
	}
	n.started = true
	if n.stopped {
		n.mu.Unlock()
		close(n.done)
		return nil
	}
	ctx, cancel := context.WithCancel(parent)
	n.cancel = cancel
	n.mu.Unlock()
	defer close(n.done)
	defer cancel()

	// In websocket mode Run owns the long connection: it starts it here,
	// restarts it whenever it ends on its own, cancels it on the way out and
	// waits for it. A broken connection never stops Run (or the server).
	wsDone := make(chan struct{})
	if n.c.CallbackMode == "websocket" {
		go func() {
			defer close(wsDone)
			n.keepWS(ctx)
		}()
	} else {
		close(wsDone)
	}
	n.poll(ctx)
	cancel()
	<-wsDone
	return nil
}

// keepWS runs the long connection until ctx ends. Each time it ends on its
// own (a refused app secret, long connection not enabled, reconnects used up)
// the error is logged and the connection started again after a wait that
// doubles from wsBackoff to maxBackoff; a connection that lasted maxBackoff
// starts the wait over.
func (n *Notifier) keepWS(ctx context.Context) {
	wait := wsBackoff
	for {
		began := n.now()
		err := n.startWS(ctx)
		if ctx.Err() != nil {
			return
		}
		if n.now().Sub(began) >= maxBackoff {
			wait = wsBackoff
		}
		msg := "connection ended"
		if err != nil {
			msg = err.Error()
		}
		slog.Default().Error("lark notify: long connection ended; restarting", slog.String("tenant", n.c.Tenant),
			slog.String("error", msg), slog.Duration("retry", wait))
		if n.sleep(ctx, wait) != nil {
			return
		}
		wait = min(wait*2, maxBackoff)
	}
}

func (n *Notifier) poll(ctx context.Context) {
	base := time.Duration(n.c.PollSeconds) * time.Second
	wait := base
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		if err := n.Sync(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			wait = min(wait*2, maxBackoff)
			slog.Default().Warn("lark notify sync failed", slog.String("tenant", n.c.Tenant), slog.String("error", err.Error()), slog.Duration("retry", wait))
		} else {
			wait = base
		}
		timer.Reset(wait)
	}
}

// Stop cancels Run and waits for it to return. It is idempotent and may be
// called before Run starts, which then returns at once.
func (n *Notifier) Stop(ctx context.Context) error {
	n.mu.Lock()
	n.stopped = true
	started, cancel := n.started, n.cancel
	n.mu.Unlock()
	if !started {
		return nil
	}
	if cancel != nil {
		cancel()
	}
	select {
	case <-n.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
