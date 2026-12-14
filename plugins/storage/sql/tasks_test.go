package sql_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/task"
)

func TestImmutableCommitsAndTenantBoundary(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "db"))
	ctx := context.Background()
	err := s.Do(ctx, func(tx context.Context) error {
		if err := s.CreateTask(tx, task.Task{Tenant: "t", ID: "a"}); err != nil {
			return err
		}
		return s.Append(tx, commit.Commit{Tenant: "t", TaskID: "a", ID: "c1", Author: "u", Kind: "comment", Body: "first"})
	})
	if err != nil {
		t.Fatal(err)
	}
	err = s.Do(ctx, func(tx context.Context) error {
		return s.Append(tx, commit.Commit{Tenant: "t", TaskID: "a", ID: "c1", Body: "overwrite"})
	})
	if !errors.Is(err, fault.ErrConflict) {
		t.Fatalf("overwrite: %v", err)
	}
	err = s.Do(ctx, func(tx context.Context) error {
		return s.Append(tx, commit.Commit{Tenant: "t", TaskID: "a", ID: "c2", Author: "u", Kind: "comment", Body: "correction", RefID: "c1"})
	})
	if err != nil {
		t.Fatal(err)
	}
	cs, err := s.List(ctx, "t", "a", 0, 10)
	if err != nil || len(cs) != 2 || cs[0].Body != "first" || cs[1].RefID != "c1" {
		t.Fatalf("commits %v %v", cs, err)
	}
	if _, err = s.Get(ctx, "other", "a", "c1"); !errors.Is(err, fault.ErrNotFound) {
		t.Fatal(err)
	}
}
