// Package reminder publishes inactivity notices without controlling executions.
package reminder

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/lengzhao/pluginkit"
	"github.com/lengzhao/taskloom/cap/notify"
	"github.com/lengzhao/taskloom/cap/record"
	"github.com/lengzhao/taskloom/cap/unitofwork"
)

type Config struct {
	Enabled bool    `json:"enabled"`
	Agent   []int64 `json:"agentAfterMinutes"`
	Owner   []int64 `json:"ownerAfterMinutes"`
	Repeat  int64   `json:"repeatMinutes"`
}

func (c Config) Validate() error {
	for _, steps := range [][]int64{c.Agent, c.Owner} {
		prev := int64(0)
		for _, v := range steps {
			if v <= prev || v > math.MaxInt32 {
				return errors.New("reminder thresholds must be increasing positive minutes")
			}
			prev = v
		}
		if prev == 0 || c.Repeat <= 0 || c.Repeat > math.MaxInt32 {
			return errors.New("reminder requires thresholds and a positive repeatMinutes")
		}
	}
	return nil
}

type Targets interface {
	ReminderTargets(context.Context, string, string) (agent, owner string, retry bool, err error)
}
type Deps struct {
	Transactions unitofwork.Manager `json:"transactions"`
	Clocks       notify.Clocks      `json:"clocks"`
	Events       record.EventWriter `json:"events"`
	Targets      Targets            `json:"targets"`
}
type Worker struct {
	c       Config
	d       Deps
	mu      sync.Mutex
	cancel  context.CancelFunc
	stopped bool
	done    chan struct{}
}

func init() { pluginkit.Register("notify/reminder", New) }

func New(c Config, d Deps) (*Worker, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	if d.Transactions == nil || d.Clocks == nil || d.Events == nil || d.Targets == nil {
		return nil, errors.New("missing reminder dependencies")
	}
	return &Worker{c: c, d: d, done: make(chan struct{})}, nil
}

func (w *Worker) Run(parent context.Context) error {
	w.mu.Lock()
	if w.stopped {
		w.mu.Unlock()
		return nil
	}
	if w.cancel != nil {
		w.mu.Unlock()
		return errors.New("reminder already started")
	}
	ctx, cancel := context.WithCancel(parent)
	w.cancel = cancel
	w.mu.Unlock()
	defer close(w.done)
	defer cancel()
	if !w.c.Enabled {
		<-ctx.Done()
		return nil
	}
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		if err := w.Sync(ctx, time.Now()); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "task reminder scan failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func (w *Worker) Stop(ctx context.Context) error {
	w.mu.Lock()
	w.stopped = true
	cancel := w.cancel
	w.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	select {
	case <-w.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Only catch up the latest threshold per audience after downtime.
func stage(age int64, steps []int64, repeat int64) (last, next int64) {
	for _, v := range steps {
		if age < v {
			return last, v
		}
		last = v
	}
	last += (age - last) / repeat * repeat
	return last, last + repeat
}

func (w *Worker) Sync(ctx context.Context, now time.Time) error {
	if !w.c.Enabled {
		return nil
	}
	// Exclude recent activity before acquiring the global write lock.
	inactiveBy := now.UnixMilli() - min(w.c.Agent[0], w.c.Owner[0])*minute
	var first error
	after := ""
	for {
		keys, err := w.d.Clocks.DueClocks(ctx, now.UnixMilli(), inactiveBy, after, 100)
		if err != nil {
			return err
		}
		for _, k := range keys {
			if err := ctx.Err(); err != nil {
				return err
			}
			after = k
			if err := w.d.Transactions.Do(ctx, func(tx context.Context) error { return w.check(tx, k, now.UnixMilli()) }); err != nil && first == nil {
				first = err
			}
		}
		if len(keys) < 100 {
			return first
		}
	}
}

const minute = 60000

func (w *Worker) check(ctx context.Context, k string, now int64) error {
	c, err := w.d.Clocks.ClockForUpdate(ctx, k)
	if err != nil {
		return err
	}
	age := (now - c.ActivityMS) / minute
	a, an := stage(age, w.c.Agent, w.c.Repeat)
	o, on := stage(age, w.c.Owner, w.c.Repeat)
	next := c.ActivityMS + min(an, on)*minute
	if a > c.AgentMinutes || o > c.OwnerMinutes {
		agent, owner, retry, err := w.d.Targets.ReminderTargets(ctx, c.Tenant, c.TaskID)
		if err != nil {
			return err
		}
		if retry {
			// Access changes need not produce a task event. Preserve the original activity.
			return w.d.Clocks.SaveClock(ctx, c, min(next, now+15*minute))
		}
		if agent == "" {
			// A task change re-arms this clock, including releases and child completion.
			return w.d.Clocks.SaveClock(ctx, c, math.MaxInt64)
		}
		emit := func(kind string) error {
			return w.d.Events.AppendEvent(ctx, record.Event{Tenant: c.Tenant, Resource: c.TaskID, Kind: kind, Operation: fmt.Sprintf("任务已有 %d 分钟无业务动态，请自行判断是否跟进，正常处理中可忽略", age)})
		}
		sent := a > c.AgentMinutes
		if sent {
			if err := emit(record.EventAgentReminder); err != nil {
				return err
			}
			c.AgentMinutes = a
		}
		if o > c.OwnerMinutes {
			if !sent || owner != agent {
				if err := emit(record.EventOwnerReminder); err != nil {
					return err
				}
			}
			c.OwnerMinutes = o
		}
	}
	return w.d.Clocks.SaveClock(ctx, c, next)
}
