package sql

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/delivery"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/task"
	"github.com/lengzhao/taskloom/cap/taskview"
	"github.com/lengzhao/taskloom/plugins/flow"
	view "github.com/lengzhao/taskloom/plugins/taskview"
	"gorm.io/gorm/logger"
)

// Measure the query itself, excluding authentication and policy lookups.
type viewCaller struct{}

func (viewCaller) InitialScope(context.Context, identity.Principal, task.Task) (string, error) {
	return "", nil
}

func (viewCaller) Authenticate(context.Context, string) (identity.Principal, error) {
	return identity.Principal{Tenant: "t", ID: "owner", Kind: "human"}, nil
}
func (viewCaller) Check(context.Context, identity.Principal, string, string) error { return nil }

type readCounter struct {
	logger.Interface
	count int
}

func (c *readCounter) Trace(context.Context, time.Time, func() (string, int64), error) { c.count++ }

func pendingView(tb testing.TB) (*view.Query, *readCounter) {
	tb.Helper()
	ctx := context.Background()
	s, err := New(Config{Driver: "sqlite", DSN: filepath.Join(tb.TempDir(), "db")})
	if err != nil {
		tb.Fatal(err)
	}
	if err = s.Open(ctx); err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { s.Close(ctx) })
	fl, err := flow.New(flow.Config{}, flow.Deps{Waits: s, Positions: s, Results: s, Reviews: s, Questions: s, Commits: s, Plan: s})
	if err != nil {
		tb.Fatal(err)
	}
	if err = s.Do(ctx, func(tx context.Context) error {
		tk := task.Task{Tenant: "t", ID: "a", Owner: "owner"}
		if e := s.CreateTask(tx, tk); e != nil {
			return e
		}
		_, e := fl.Initialize(tx, tk, "manual")
		if e != nil {
			return e
		}
		if e = s.Append(tx, commit.Commit{Tenant: "t", TaskID: "a", ID: "r", Kind: "result", Author: "worker", Body: "done"}); e != nil {
			return e
		}
		return s.RegisterResult(tx, delivery.Result{Tenant: "t", TaskID: "a", CommitID: "r"})
	}); err != nil {
		tb.Fatal(err)
	}
	q, err := view.NewQuery(view.QueryDeps{Initial: viewCaller{}, Transactions: s, Commits: s, Tasks: s, Flow: fl, Executions: s, Plan: s, Participants: s, Identity: viewCaller{}, Authorization: viewCaller{}})
	if err != nil {
		tb.Fatal(err)
	}
	counter := &readCounter{Interface: s.rdb.Logger}
	s.rdb.Logger = counter
	return q, counter
}

func measurePending(tb testing.TB, q *view.Query, c *readCounter, detail bool) int {
	tb.Helper()
	c.count = 0
	if detail {
		v, e := q.Read(context.Background(), "", "a", taskview.TimelineFilter{})
		if e != nil || !v.CanReview {
			tb.Fatal(v, e)
		}
	} else {
		rows, _, e := q.List(context.Background(), "", taskview.ListFilter{IDs: []string{"a"}})
		if e != nil || len(rows) != 1 || rows[0].NextActor != taskview.ActorReviewer {
			tb.Fatal(rows, e)
		}
	}
	return c.count
}
func TestPendingViewReads(t *testing.T) {
	q, c := pendingView(t)
	for _, detail := range []bool{true, false} {
		n := measurePending(t, q, c, detail)
		limit := 11
		if detail {
			limit = 12
		}
		if n == 0 || n > limit {
			t.Fatalf("detail=%t SQL=%d, expected 1..%d", detail, n, limit)
		}
	}
}
func BenchmarkPendingView(b *testing.B) {
	for name, detail := range map[string]bool{"detail": true, "list": false} {
		b.Run(name, func(b *testing.B) {
			q, c := pendingView(b)
			var total int
			for b.Loop() {
				total += measurePending(b, q, c, detail)
			}
			b.ReportMetric(float64(total)/float64(b.N), "SQL/op")
		})
	}
}
