package sql_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lengzhao/taskloom/cap/record"
	"github.com/lengzhao/taskloom/plugins/notify/reminder"
	store "github.com/lengzhao/taskloom/plugins/storage/sql"
)

func BenchmarkWriteContention(b *testing.B) {
	for _, tc := range []struct{ workers, tenants, stores int }{{1, 1, 1}, {8, 1, 1}, {8, 8, 1}, {8, 8, 4}, {8, 8, 8}} {
		b.Run(fmt.Sprintf("writers%d-tenants%d-stores%d", tc.workers, tc.tenants, tc.stores), func(b *testing.B) {
			path := filepath.Join(b.TempDir(), "load.db")
			logs := make([]*reminder.Events, tc.stores)
			stores := make([]*store.Store, tc.stores)
			for i := range stores {
				stores[i] = openLoadStore(b, path)
				logs[i] = journal(b, stores[i])
			}
			total, queue := make([]time.Duration, b.N), make([]time.Duration, b.N)
			var wg sync.WaitGroup
			start := make(chan struct{})
			for i := range tc.workers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					s := stores[i%len(stores)]
					e := record.Event{Tenant: fmt.Sprint(i % tc.tenants), Resource: fmt.Sprint(i), Kind: record.EventTaskChanged}
					<-start
					for j := i; j < b.N; j += tc.workers {
						t := time.Now()
						err := s.Do(b.Context(), func(tx context.Context) error {
							queue[j] = time.Since(t)
							return logs[i%len(stores)].AppendEvent(tx, e)
						})
						total[j] = time.Since(t)
						if err != nil {
							b.Error(err)
							return
						}
					}
				}()
			}
			b.ResetTimer()
			close(start)
			wg.Wait()
			b.StopTimer()
			slices.Sort(queue)
			slices.Sort(total)
			b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "tx/s")
			b.ReportMetric(float64(queue[b.N*95/100])/1e6, "entry-p95-ms")
			b.ReportMetric(float64(total[b.N*95/100])/1e6, "p95-ms")
			b.ReportMetric(float64(total[b.N*99/100])/1e6, "p99-ms")
			b.ReportMetric(float64(total[b.N-1])/1e6, "max-ms")
		})
	}
}

func BenchmarkReminderPage(b *testing.B) {
	s := open(b, filepath.Join(b.TempDir(), "load.db"))
	log := journal(b, s)
	if err := s.Do(b.Context(), func(tx context.Context) error {
		for i := range 1000 {
			if err := log.AppendEvent(tx, record.Event{Tenant: "t", Resource: fmt.Sprint(i), Kind: record.EventTaskChanged}); err != nil {
				return err
			}
		}
		for i := range 1000 {
			if err := log.AppendEvent(tx, record.Event{Tenant: "t", Resource: fmt.Sprint(i), Kind: record.EventAgentReminder}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		b.Fatal(err)
	}
	page, err := log.ReadEvents(b.Context(), "t", 0, 1000)
	if err != nil || len(page) != 1000 {
		b.Fatal(err)
	}
	b.ResetTimer()
	for range b.N {
		rows, err := log.ReadEvents(b.Context(), "t", page[999].Sequence, 1000)
		if err != nil || len(rows) != 1000 || rows[999].Superseded {
			b.Fatal(err)
		}
	}
}

func journal(t testing.TB, s *store.Store) *reminder.Events {
	t.Helper()
	log, err := reminder.NewEvents(reminder.EventDeps{Journal: s, Index: s})
	if err != nil {
		t.Fatal(err)
	}
	return log
}

func TestReminderJournalPages(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "events.db"))
	log := journal(t, s)
	ctx := t.Context()
	appendKinds := func(tx context.Context, tenant string, kinds ...string) error {
		for _, kind := range kinds {
			if err := log.AppendEvent(tx, record.Event{Tenant: tenant, Resource: "same", Kind: kind}); err != nil {
				return err
			}
		}
		return nil
	}
	if err := s.Do(ctx, func(tx context.Context) error {
		if err := appendKinds(tx, "a", record.EventTaskChanged, record.EventAgentReminder, record.EventOwnerReminder, record.EventAgentReminder); err != nil {
			return err
		}
		return appendKinds(tx, "b", record.EventTaskChanged, record.EventAgentReminder)
	}); err != nil {
		t.Fatal(err)
	}
	first, err := log.ReadEvents(ctx, "a", 0, 2)
	if err != nil || len(first) != 2 || !first[1].Superseded {
		t.Fatal(first, err)
	}
	after := first[1].Sequence
	check := func(stale bool) {
		t.Helper()
		page, err := log.ReadEvents(ctx, "a", after, 2)
		if err != nil || len(page) != 2 || page[0].Superseded != stale || page[1].Superseded != stale || page[0].Sequence <= after || page[1].Sequence <= page[0].Sequence {
			t.Fatal(page, err)
		}
		other, err := log.ReadEvents(ctx, "b", 0, 2)
		if err != nil || len(other) != 2 || other[1].Superseded {
			t.Fatal(other, err)
		}
	}
	check(false)
	if err := s.Do(ctx, func(tx context.Context) error {
		if err := appendKinds(tx, "a", record.EventTaskChanged); err != nil {
			return err
		}
		return appendKinds(tx, "missing", record.EventOwnerReminder)
	}); err == nil {
		t.Fatal("missing clock should roll back both writes")
	}
	check(false)
	if err := s.Do(ctx, func(tx context.Context) error { return appendKinds(tx, "a", record.EventTaskChanged) }); err != nil {
		t.Fatal(err)
	}
	check(true)
}

// scripts/bench-postgres.sh supplies only the ephemeral container's loopback port.
func openLoadStore(b *testing.B, path string) *store.Store {
	port := os.Getenv("TASKLOOM_BENCH_PG_PORT")
	if port == "" {
		return open(b, path)
	}
	n, err := strconv.ParseUint(port, 10, 16)
	password := os.Getenv("TASKLOOM_BENCH_PG_PASSWORD")
	if err != nil || n == 0 || len(password) != 48 {
		b.Fatal("use scripts/bench-postgres.sh")
	}
	for _, c := range password {
		if !strings.ContainsRune("0123456789abcdef", c) {
			b.Fatal("invalid temporary password")
		}
	}
	s, err := store.New(store.Config{Driver: "postgres", DSN: fmt.Sprintf("host=127.0.0.1 port=%d user=postgres password=%s dbname=taskloom_bench sslmode=disable", n, password)})
	if err != nil {
		b.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(b.Context(), 20*time.Second)
	defer cancel()
	if err = s.Open(ctx); err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if err := s.Close(context.Background()); err != nil {
			b.Error(err)
		}
	})
	return s
}
