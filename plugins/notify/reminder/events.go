package reminder

import (
	"context"
	"errors"
	"time"

	"github.com/lengzhao/pluginkit"
	"github.com/lengzhao/taskloom/cap/record"
)

// Journal returns the timestamp and sequence actually persisted in the command.
type Journal interface {
	record.EventReader
	AppendStampedEvent(context.Context, record.Event) (int64, time.Time, error)
}
type ClockIndex interface {
	ResetActivity(context.Context, string, string, int64) error
	SetAgentSequence(context.Context, string, string, int64) error
	SetOwnerSequence(context.Context, string, string, int64) error
	ReminderSequences(context.Context, string, []string) (map[int64]bool, error)
}
type EventDeps struct {
	Journal Journal    `json:"journal"`
	Index   ClockIndex `json:"index"`
}

type Events struct {
	record.EventReader
	journal Journal
	index   ClockIndex
}

func init() {
	pluginkit.Register("notify/reminder-events", func(_ struct{}, d EventDeps) (*Events, error) { return NewEvents(d) })
}
func NewEvents(d EventDeps) (*Events, error) {
	if d.Journal == nil || d.Index == nil {
		return nil, errors.New("missing reminder event dependencies")
	}
	return &Events{EventReader: d.Journal, journal: d.Journal, index: d.Index}, nil
}

func (e *Events) AppendEvent(ctx context.Context, v record.Event) error {
	seq, at, err := e.journal.AppendStampedEvent(ctx, v)
	if err != nil {
		return err
	}
	switch v.Kind {
	case record.EventTaskChanged:
		return e.index.ResetActivity(ctx, v.Tenant, v.Resource, at.UnixMilli())
	case record.EventAgentReminder:
		return e.index.SetAgentSequence(ctx, v.Tenant, v.Resource, seq)
	case record.EventOwnerReminder:
		return e.index.SetOwnerSequence(ctx, v.Tenant, v.Resource, seq)
	}
	return nil
}

// Sequences are globally unique. Retain stale rows so every cursor advances.
func (e *Events) ReadEvents(ctx context.Context, tenant string, after int64, limit int) ([]record.Event, error) {
	page, err := e.journal.ReadEvents(ctx, tenant, after, limit)
	if err != nil {
		return nil, err
	}
	var ids []string
	seen := map[string]bool{}
	for _, r := range page {
		if (r.Kind == record.EventAgentReminder || r.Kind == record.EventOwnerReminder) && !seen[r.Resource] {
			ids = append(ids, r.Resource)
			seen[r.Resource] = true
		}
	}
	if len(ids) == 0 {
		return page, nil
	}
	current, err := e.index.ReminderSequences(ctx, tenant, ids)
	if err != nil {
		return nil, err
	}
	for i, r := range page {
		if r.Kind == record.EventAgentReminder || r.Kind == record.EventOwnerReminder {
			page[i].Superseded = !current[r.Sequence]
		}
	}
	return page, nil
}
