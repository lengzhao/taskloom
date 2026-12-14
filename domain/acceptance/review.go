// Package acceptance checks review eligibility against task facts.
package acceptance

import (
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
func BasisBlock(t task.Task, basis int64) string {
	if basis != t.BasisVersion {
		return fault.CodeBasisChanged
	}
	return ""
}
