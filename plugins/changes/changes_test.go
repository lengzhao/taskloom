package changes_test

import (
	"context"
	"errors"
	"testing"

	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/record"
	"github.com/lengzhao/taskloom/plugins/changes"
	"github.com/lengzhao/taskloom/plugins/security/securitytest"
)

// flooredEvents pretends events up to floor were pruned.
type flooredEvents struct {
	record.EventReader
	floor int64
}

func (f flooredEvents) EventFloor(context.Context) (int64, error) { return f.floor, nil }

// A cursor older than the retained events must resync; a fresh cursor
// (taken from an empty one) is never below the floor.
func TestChangesBelowFloorRequireResync(t *testing.T) {
	ctx := context.Background()
	env := securitytest.New(t)
	token := env.Admin
	svc, e := changes.New(struct{}{}, changes.Deps{Transactions: env.Store, Identity: env.Identity, Authorization: env.Authorization, Events: flooredEvents{env.Store, 1}})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = svc.Changes(ctx, token, "0"); !errors.Is(e, fault.ErrConflict) {
		t.Fatal("stale cursor accepted", e)
	}
	var coded *fault.Error
	if !errors.As(e, &coded) || coded.Code != fault.CodeResyncRequired {
		t.Fatal("resync code", e)
	}
	start, e := svc.Changes(ctx, token, "")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = svc.Changes(ctx, token, start.Cursor); e != nil {
		t.Fatal("fresh cursor rejected", start.Cursor, e)
	}
}
