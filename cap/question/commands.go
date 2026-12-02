package question

import (
	"context"

	"github.com/lengzhao/taskloom/cap/flow"
)

// Ask raises a request for input to the task owner inside the round the
// caller saw; Answer replies to one open question of the current round.
// Addressee is optional: empty asks the task owner; otherwise it must be a
// current task participant and active member other than the asker.
type Ask struct {
	TaskID, RoundID, Body, Addressee string
}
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
