// Package changes is the change feed clients follow to know what to re-read.
// The cursor is the event sequence; every event is re-authorized when read,
// so a cursor grants nothing.
package changes

import "context"

type Change struct{ TaskID, Kind string }
type Page struct {
	Changes []Change
	Cursor  string
}
type Feed interface {
	Changes(ctx context.Context, credential, cursor string) (Page, error)
}
