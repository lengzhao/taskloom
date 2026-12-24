// Package taskview is the read contract of a task: the page a person or an
// Agent reads (task, per-viewer snapshot, timeline page), the task list and
// paged result text. Everything in it is derived from task facts on read.
package taskview

import (
	"context"
	"time"

	"github.com/lengzhao/taskloom/cap/acceptance"
	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/delivery"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/question"
	"github.com/lengzhao/taskloom/cap/task"
	"github.com/lengzhao/taskloom/cap/taskwait"
)

// Actor names who must act next for the task to move. Empty means nothing is
// pending from a fixed role; Position.Waiting still carries step-specific text.
type Actor string

const (
	ActorOwner    Actor = "owner"
	ActorAssignee Actor = "assignee"
	ActorReviewer Actor = "reviewer"
	// ActorAddressee means whoever an open question of the task was asked of.
	ActorAddressee Actor = "addressee"
)

// Action keys of Snapshot.Blocked. Its reason codes live in cap/fault; they
// explain a false Can* flag to the current viewer, and commands still
// re-check on write.
const (
	ActionOpen   = "open"
	ActionSubmit = "submit"
	ActionReview = "review"
)

// OpenQuestion is an unanswered question with what its commit says.
type OpenQuestion struct {
	question.Question
	Asker, Body string
	// Options and Recommended are the ready answers the asker offered, if any.
	Options     []string `json:",omitempty"`
	Recommended string   `json:",omitempty"`
	AskedAt     time.Time
}

// Reason explains why an action is not available to the viewer now.
type Reason struct{ Code, Message string }

// PlanTask is a readable neighbour in the work breakdown.
type PlanTask struct {
	TaskID, Title string

	Status flow.Phase
	State  flow.Step
}

type Snapshot struct {
	taskwait.State
	CanWait      bool `json:",omitempty"`
	CanClearWait bool `json:",omitempty"`
	// CanSplit says the viewer may create a child under this task.
	CanSplit          bool
	InitialAssignment string `json:",omitempty"` // any, self or empty
	// Viewer is the caller's subject; the other per-viewer fields are judged for it.
	Viewer       string
	ResultCommit *commit.Commit
	Assignee     string
	NextActor    Actor
	// ForMe says NextActor is the viewer, judged as for a list row.
	ForMe bool `json:",omitempty"`
	// Blocked holds, for actions relevant to this viewer, why each is not
	// allowed now: a stable code and its text from fault.Message.
	Blocked                                             map[string]Reason `json:",omitempty"`
	CanOpen, CanSubmit, CanReview, CanManage, CanAssign bool
	Position                                            flow.Position
	Execution                                           *execution.Execution
	Result                                              *delivery.Result
	Review                                              *acceptance.Review
	// Questions are the open requests for input of the active task,
	// with the asking commit's author, text and time so a reader need not
	// find that commit in the timeline.
	Questions []OpenQuestion `json:",omitempty"`
	// Parent and Children are the direct relations the viewer may read; a
	// relation grants no access. HiddenChildren says only that a
	// subtask exists that the viewer cannot read.
	Parent         *PlanTask  `json:",omitempty"`
	Children       []PlanTask `json:",omitempty"`
	HiddenChildren bool       `json:",omitempty"`
	// Participants are the task's current participants, the subjects a
	// question may name as Addressee besides the owner.
	Participants []string `json:",omitempty"`
}

// Summary is one row of the task list, all derived from facts on read: the
// task, its lifecycle position, who handles it, its direct parent (an ID is
// not a secret; its title shows only if readable), who must act next and when
// its timeline last changed. ForMe says the caller is that next actor.
type Summary struct {
	taskwait.State
	CanSplit bool
	// DelegatedBy is disclosed only to the assigned Agent when its own
	// human owner made the current assignment.
	DelegatedBy string `json:",omitempty"`
	// Active rows only. NeedsClaim means the assignee lacks a writable
	// execution, not that any external process has stopped.
	NeedsClaim      bool `json:",omitempty"`
	RejectedResults int  `json:",omitempty"`
	Task            task.Task
	Position        flow.Position
	Assignee        string `json:",omitempty"`
	ParentID        string `json:",omitempty"`
	NextActor       Actor  `json:",omitempty"`
	ForMe           bool   `json:",omitempty"`
	// Joined says the caller is one of the task's own participants; taking
	// part through a project or an owned Agent does not count.
	Joined    bool `json:",omitempty"`
	UpdatedAt time.Time
}

// ListFilter narrows the task list. IDs, when given, limits it to those tasks
// (at most task.MaxPick), so a client can refresh only what changed. Mine
// keeps the caller's work: tasks waiting on the caller first, then tasks the
// caller owns or handles that wait on their subtasks.
//
// Limit, when set (1..MaxListLimit), returns one page of at most Limit rows
// and a next cursor; Cursor continues after the previous page. Pages are in
// task-ID order (Mine orders within the page). Without Limit the whole list is
// returned, as before. IDs and Limit do not combine.
//
// Query, when it holds words, keeps tasks whose title or goal contains every
// one of its whitespace-separated words (at most MaxQueryWords), ignoring
// case. It combines with every other field.
type ListFilter struct {
	Status                    flow.Phase
	Owner, Assignee, ParentID string
	Unassigned                *bool
	// ProjectID restricts readable tasks to one project before pagination.
	ProjectID string
	IDs       []string
	Mine      bool
	// Reviewable selects pending results the caller can review, even if a question takes priority.
	Reviewable bool `json:"-"`
	Limit      int
	Cursor     string
	Query      string
}

// MaxListLimit bounds one list page.
const MaxListLimit = 200

// MaxQueryWords bounds how many words one list query may hold.
const MaxQueryWords = 8

// View is everything one task page shows: the task, the caller's snapshot and
// one page of the timeline selected by TimelineFilter.
// Earlier says older commits precede the page; More says an incremental page has successors.
type View struct {
	Task task.Task
	Snapshot
	Commits                   []commit.Commit
	Earlier                   bool `json:",omitempty"`
	More                      bool `json:",omitempty"`
	CanComment                bool
	CanUpload, ProgressFenced bool
}

// TimelineFilter selects a page. After, when non-nil (including zero),
// returns the earliest commits strictly after that sequence. Before and After
// are mutually exclusive. Limit defaults to TimelinePage and may not exceed it.
type TimelineFilter struct {
	Before    int64
	After     *int64
	AfterTask *int64 // exclusive task-local position, mutually exclusive with Before and After
	Limit     int
}

// TimelinePage is how many commits one View carries.
const TimelinePage = 100

// ResultPageCharacters bounds result text returned by each read. A page of
// multi-byte text stays well under the 8 KiB a tool output is commonly shown
// in full, so one page is one call.
const ResultPageCharacters = 2000

// ResultPage reads immutable result text in Unicode character pages. A cursor
// is an offset within the explicitly named result; it never grants access.
type ResultPage struct {
	TaskID     string        `json:"task_id"`
	ResultID   string        `json:"result_id"`
	Text       string        `json:"text"`
	NextCursor string        `json:"next_cursor,omitempty"`
	Files      []string      `json:"files,omitempty"`
	Links      []commit.Link `json:"links,omitempty"`
}

type Queries interface {
	ReadResult(ctx context.Context, token, taskID, resultID, cursor string) (ResultPage, error)
	// Read returns the task the caller may read with one timeline page: the
	// newest commits by default, or a page selected by filter.
	Read(ctx context.Context, token, taskID string, filter TimelineFilter) (View, error)
	// List returns the rows and, for a paged request with more to read, the
	// cursor of the next page ("" when the list is complete).
	List(ctx context.Context, token string, filter ListFilter) ([]Summary, string, error)
}
