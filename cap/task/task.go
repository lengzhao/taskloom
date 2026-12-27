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
	ReviewAgent                                 string `json:"-"` // scoped to the current delivery, reset on replacement or ownership change
	Tenant                                      string `json:"-"`
	ID, Title, Goal, Criteria, Owner, ProjectID string
	ParentID                                    string `json:"-"` // internal; task views filter related content
	// Tags are IDs from the tenant's tag vocabulary; they only classify.
	Tags []string `json:",omitempty"`
	// Sequence is the task's creation order, taken from the global counter
	// that also orders commits and events when the task is stored. A child is
	// always newer than its parent, which keeps the work breakdown acyclic.
	Sequence int64 `json:"-"`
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
}

func (t Task) Reviewer() string {
	if t.ReviewAgent != "" {
		return t.ReviewAgent
	}
	return t.Owner
}
