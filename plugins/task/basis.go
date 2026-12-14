package task

import (
	"strings"

	"github.com/lengzhao/taskloom/cap/fault"
)

// validTitle checks the task title.
func validTitle(title string) error {
	switch {
	case strings.TrimSpace(title) == "":
		return fault.Input(fault.CodeRequired, "Title")
	case len(title) > 200:
		return fault.Input("too_long", "Title")
	}
	return nil
}

// validBasis names the first basis field at fault.
func validBasis(goal, criteria string) error {
	switch {
	case strings.TrimSpace(goal) == "":
		return fault.Input(fault.CodeRequired, "Goal")
	case len(goal) > 20000:
		return fault.Input("too_long", "Goal")
	case len(criteria) > 20000:
		return fault.Input("too_long", "Criteria")
	}
	return nil
}
