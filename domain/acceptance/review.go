// Package acceptance checks review eligibility against task facts.
package acceptance

import (
	"github.com/lengzhao/taskloom/cap/acceptance"
	"github.com/lengzhao/taskloom/cap/delivery"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/task"
)

func ReviewerBlock(p identity.Principal, t task.Task, pos flow.Position) string {
	switch {
	case pos.Status != flow.PhaseActive:
		return fault.CodeTaskNotActive
	case pos.Acceptance != flow.AcceptanceManual:
		return fault.CodeStepNotOpen
	case p.Kind != "human" || p.ID != t.Owner:
		return fault.CodeNotReviewer
	}
	return ""
}

// Pending accepts both the raw absence of a verdict and the view's derived pending review.
// An owner's own submission can remain active for questions without needing review.
func Pending(pos flow.Position, review *acceptance.Review) bool {
	return pos.Status == flow.PhaseActive && pos.State == flow.StepAccepting && pos.Acceptance == flow.AcceptanceManual &&
		(review == nil || review.Outcome == acceptance.OutcomePending)
}

// SplitBlock checks the parent facts shared by task creation and read views.
// An unresolved question can change the next actor without reopening the tree.
func SplitBlock(pos flow.Position, result *delivery.Result, review *acceptance.Review) string {
	if pos.Status != flow.PhaseActive {
		return fault.CodeTaskNotActive
	}
	if result != nil && (review == nil || review.Outcome != acceptance.OutcomeRejected) {
		return fault.CodeStepNotOpen
	}
	return ""
}
