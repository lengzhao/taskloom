// Package task defines task facts independently of timeline storage.
package task

import (
	"context"
	"errors"
	"sort"

	"github.com/lengzhao/taskloom/cap/fault"
)

// Tenant and Sequence are internal: the tenant always comes from
// authentication, so neither is part of the JSON a caller reads.
type Task struct {
	Tenant                                      string `json:"-"`
	ID, Title, Goal, Criteria, Owner, ProjectID string
	// BasisVersion is the task's only delivery-basis version: it changes with
	// goal, criteria or the set of required subtasks. The title only names the
	// task and is outside the basis. Executions, results, reviews and edits are
	// pinned to it.
	BasisVersion int64
	// Tags are IDs from the tenant's tag vocabulary; they only classify.
	Tags []string `json:",omitempty"`
	// Sequence is the task's creation order, taken from the global counter
	// that also orders commits and events when the task is stored. A child is
	// always newer than its parent, which keeps the work breakdown acyclic.
	Sequence int64 `json:"-"`
}

// BasisChange contains only fields the named basis update may change; it
// always advances the basis version.
type BasisChange struct {
	Tenant, TaskID, Goal, Criteria string
}

// Reader is used by access checks without write authority.
type Reader interface {
	GetTask(ctx context.Context, tenant, taskID string) (Task, error)
}

// Lister adds tenant-wide listing for read-only aggregations.
type Lister interface {
	Reader
	ListTasks(ctx context.Context, tenant string) ([]Task, error)
	// ListTasksAfter reads at most limit tasks with IDs after the given one,
	// in ID order, so a long list can be read in bounded batches.
	ListTasksAfter(ctx context.Context, tenant, after string, limit int) ([]Task, error)
}

// MaxPick bounds how many tasks one list request may name.
const MaxPick = 100

// Pick reads the named tasks, or every task of the tenant when ids is empty,
// in ID order. A named task that does not exist is left out, like one the
// caller may not read, so a list filtered by ID says nothing more than the
// full list would.
func Pick(ctx context.Context, l Lister, tenant string, ids []string) ([]Task, error) {
	if len(ids) == 0 {
		return l.ListTasks(ctx, tenant)
	}
	if len(ids) > MaxPick {
		return nil, fault.ErrInput
	}
	seen := map[string]bool{}
	out := []Task{}
	for _, id := range ids {
		if id == "" {
			return nil, fault.ErrInput
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		t, err := l.GetTask(ctx, tenant, id)
		if errors.Is(err, fault.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// BasisAdvancer is used by the plan command: a change to the required
// subtasks alters what a delivery must satisfy without touching the text.
type BasisAdvancer interface {
	Reader
	AdvanceBasis(ctx context.Context, tenant, taskID string) (Task, error)
}

// OwnerSetter changes who is responsible for a task; it alters no basis.
type OwnerSetter interface {
	Reader
	SetOwner(ctx context.Context, tenant, taskID, owner string) (Task, error)
}

// Store is the task use-case consumer's cohesive read/write capability.
type Store interface {
	// SetTags replaces the task's tags; it alters no basis.
	SetTags(ctx context.Context, tenant, taskID string, tags []string) (Task, error)
	Lister
	CreateTask(ctx context.Context, value Task) error
	UpdateBasis(ctx context.Context, change BasisChange) (Task, error)
	// Rename replaces the title; it alters no basis.
	Rename(ctx context.Context, tenant, taskID, title string) (Task, error)
}
