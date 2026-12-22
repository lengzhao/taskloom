package notify

import "context"

// Clock survives feed pruning. Minutes are offsets from the last business event.
type Clock struct {
	Tenant, TaskID                         string
	ActivityMS, AgentMinutes, OwnerMinutes int64
}

type Clocks interface {
	DueClocks(ctx context.Context, beforeMS, inactiveByMS int64, afterKey string, limit int) ([]string, error)
	ClockForUpdate(ctx context.Context, key string) (Clock, error)
	SaveClock(ctx context.Context, clock Clock, nextMS int64) error
}
