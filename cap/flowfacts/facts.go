// Package flowfacts shares the inputs and outcome of one flow evaluation.
// Returned facts belong to the caller's transaction and are never persisted.
package flowfacts

import (
	"github.com/lengzhao/taskloom/cap/acceptance"
	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/delivery"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/question"
)

type Snapshot struct {
	Position     flow.Position
	Result       *delivery.Result
	ResultCommit *commit.Commit
	Review       *acceptance.Review
	Questions    []question.Question
}
