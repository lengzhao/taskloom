package notify

import "context"

// ReminderTargets describes audiences for one task event. Individual readers
// must still be authorized against the current task facts when pulling it.
type ReminderTargets struct {
	Agent bool // at least one current actor is an eligible Agent
	Owner bool // separate escalation for a different owner of an assigned task
	Retry bool // no eligible Agent yet, but wake access may be restored
}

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
