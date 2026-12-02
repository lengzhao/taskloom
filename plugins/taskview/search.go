package taskview

import (
	"strings"

	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/task"
	"github.com/lengzhao/taskloom/cap/taskview"
)

// searchWords splits a list query into lower-case words; no words means no
// filter.
func searchWords(q string) ([]string, error) {
	words := strings.Fields(strings.ToLower(q))
	if len(words) > taskview.MaxQueryWords {
		return nil, fault.Input(fault.CodeInvalid, "q")
	}
	return words, nil
}

// matches reports whether every word appears in the task's title or goal.
func matches(t task.Task, words []string) bool {
	title, goal := strings.ToLower(t.Title), strings.ToLower(t.Goal)
	for _, w := range words {
		if !strings.Contains(title, w) && !strings.Contains(goal, w) {
			return false
		}
	}
	return true
}
