package question

import (
	"context"

	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/task"
)

// Ask raises a request for input to the task owner inside the round the
// caller saw; Answer replies to one open question of the current round.
// Addressee is optional: empty asks the task owner; otherwise it must be a
// current task participant and active member other than the asker.
//
// Options are optional ready answers, MinOptions to MaxOptions distinct
// texts of at most MaxOptionRunes runes each; the addressee may pick one or
// still answer freely. Recommended, when set, is the one option the asker
// recommends and must equal one of Options.
type Ask struct {
	TaskID, RoundID, Body, Addressee string
	Options                          []string `json:",omitempty"`
	Recommended                      string   `json:",omitempty"`
}

// Limits on the ready answers of a question.
const (
	MinOptions     = 2
	MaxOptions     = 5
	MaxOptionRunes = 100
)

type Answer struct {
	TaskID, QuestionID, Body string
}

// Close ends an open question without its answer, so it no longer holds
// completion. Only the asker or the task owner may close it, with a reason;
// the closing commit settles the question as an answer would.
type Close struct {
	TaskID, QuestionID, Reason string
}

// KindClosed is the commit kind of a question closed without an answer.
const KindClosed = "question.closed"

// Commands asks, answers and closes questions.
type Commands interface {
	Ask(ctx context.Context, token, key string, in Ask) (flow.Ref, error)
	Answer(ctx context.Context, token, key string, in Answer) (flow.Ref, error)
	Close(ctx context.Context, token, key string, in Close) (flow.Ref, error)
}

// ClosedOnApproval is the reason recorded when the owner's approval closes
// the questions addressed to them; ClosedOnOwnerSubmit when their own
// submission as handler does.
const (
	ClosedOnApproval    = "验收通过时关闭"
	ClosedOnOwnerSubmit = "负责人完成任务时关闭"
)

// Closer closes, inside the caller's command transaction, every open question
// of the round addressed to p, each with a closing commit by p carrying the
// reason, as Close would. The caller has authorized p and announces the change.
type Closer interface {
	CloseAddressedTo(ctx context.Context, p identity.Principal, t task.Task, roundID, reason string) error
}
