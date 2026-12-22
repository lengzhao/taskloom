// Package changes serves the change feed: events after a cursor, each
// re-authorized for the caller when read.
package changes

import (
	"context"
	"errors"
	"strconv"

	"github.com/lengzhao/pluginkit"
	az "github.com/lengzhao/taskloom/cap/authorization"
	api "github.com/lengzhao/taskloom/cap/changes"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/record"
	"github.com/lengzhao/taskloom/cap/unitofwork"
)

type Actions interface {
	ChangeAction(context.Context, identity.Principal, record.Event) (string, error)
}
type Deps struct {
	Actions       Actions                `json:"actions"`
	Transactions  unitofwork.Viewer      `json:"transactions"`
	Identity      identity.Authenticator `json:"identity"`
	Authorization az.Authorizer          `json:"authorization"`
	Events        record.EventReader     `json:"events"`
}

// pageSize bounds how many events one read scans.
const pageSize = 100

type Module struct{ d Deps }

func init() { pluginkit.Register("query/changes", New) }

func New(_ struct{}, d Deps) (*Module, error) {
	if d.Transactions == nil || d.Identity == nil || d.Authorization == nil || d.Events == nil {
		return nil, errors.New("changes capabilities required")
	}
	return &Module{d}, nil
}

func (m *Module) EventSignal() <-chan struct{} { return m.d.Events.EventSignal() }

// Changes reads the change feed after a cursor. The cursor is the plain event
// sequence: every event is re-authorized for the caller when read, so a cursor
// grants nothing and needs no signature or expiry. An empty cursor returns the
// current position without replaying history.
func (m *Module) Changes(ctx context.Context, token, raw string) (api.Page, error) {
	out := api.Page{Changes: []api.Change{}}
	start := raw == ""
	var after int64
	if !start {
		n, e := strconv.ParseInt(raw, 10, 64)
		if e != nil || n < 0 {
			return out, fault.Input(fault.CodeInvalid, "cursor")
		}
		after = n
	}
	e := m.d.Transactions.View(ctx, func(tx context.Context) error {
		p, e := m.d.Identity.Authenticate(tx, token)
		if e != nil {
			return e
		}
		// Any active member follows the feed, as any may list tasks; each
		// task event is still filtered by task.read below.
		if e = m.d.Authorization.Check(tx, p, "tasks.list", p.Tenant); e != nil {
			return e
		}
		floor, e := m.d.Events.EventFloor(tx)
		if e != nil {
			return e
		}
		if !start && after < floor {
			return fault.Conflict(fault.CodeResyncRequired)
		}
		// A start position is never below the floor, even when no retained
		// event is left to move it there; otherwise its next read would resync.
		if start {
			last, e := m.d.Events.LastEventSequence(tx, p.Tenant)
			if e != nil {
				return e
			}
			out.Cursor = strconv.FormatInt(max(floor, last), 10)
			return nil
		}
		es, e := m.d.Events.ReadEvents(tx, p.Tenant, after, pageSize)
		if e != nil {
			return e
		}
		for _, event := range es {
			after = event.Sequence
			switch event.Kind {
			case record.EventTaskChanged, record.EventAgentReminder, record.EventOwnerReminder:
				if m.d.Authorization.Check(tx, p, "task.read", event.Resource) == nil {
					change := api.Change{TaskID: event.Resource, Kind: event.Kind, Sequence: event.Sequence}
					if m.d.Actions != nil {
						action, err := m.d.Actions.ChangeAction(tx, p, event)
						if err != nil {
							return err
						}
						change.Action = action
						if action != "" {
							change.Reason = event.Operation
						}
					}
					if event.Kind == record.EventTaskChanged || change.Action != "" {
						out.Changes = append(out.Changes, change)
					}
				}
			case record.EventAccessChanged:
				out.Changes = append(out.Changes, api.Change{Kind: event.Kind, Sequence: event.Sequence})
			}
		}
		out.Cursor = strconv.FormatInt(after, 10)
		return nil
	})
	return out, e
}
