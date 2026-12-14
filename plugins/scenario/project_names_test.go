package scenario_test

import (
	"errors"
	"github.com/lengzhao/taskloom/cap/catalog"
	"github.com/lengzhao/taskloom/cap/fault"
	"testing"
)

func TestProjectNameReserved(t *testing.T) {
	f := setup(t, nil)
	c := f.catalog(t)
	type result struct {
		id  string
		err error
	}
	results := make(chan result, 2)
	for _, name := range []string{"Alpha", " alpha "} {
		go func() {
			id, e := c.SaveProject(f.ctx, f.owner, "create-"+name, catalog.ProjectEdit{Name: name, Owner: "owner"})
			results <- result{id, e}
		}()
	}
	a, b := <-results, <-results
	if a.err != nil {
		a, b = b, a
	}
	if a.err != nil || !errors.Is(b.err, fault.ErrConflict) {
		t.Fatal(a.err, b.err)
	}
	if _, e := c.SaveProject(f.ctx, f.owner, "archive", catalog.ProjectEdit{ID: a.id, Name: "ALPHA", Owner: "owner", Archived: true, ExpectedVersion: 1}); e != nil {
		t.Fatal(e)
	}
	if _, e := c.SaveProject(f.ctx, f.owner, "another", catalog.ProjectEdit{Name: "alpha", Owner: "owner"}); !errors.Is(e, fault.ErrConflict) {
		t.Fatal(e)
	}
}
