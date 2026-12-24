// Package plan exposes immutable direct task relationships.
package plan

import (
	"context"
)

type Link struct {
	Tenant, ParentID, ChildID string
}

// Reader is the read-only relation view used by completion and queries.
type Reader interface {
	// Children lists the direct children of a task in a stable order.
	Children(ctx context.Context, tenant, parentID string) ([]Link, error)
}

const (
	KindChanged = "plan.changed"
	// ChildAddedPrefix precedes the child ID in the parent timeline.
	ChildAddedPrefix = "新增子任务 "
)
