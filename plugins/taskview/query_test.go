package taskview

import (
	"context"
	"errors"
	"testing"

	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/identity"
)

type testAuthorization struct{ err error }

func (a testAuthorization) Check(context.Context, identity.Principal, string, string) error {
	return a.err
}

func TestAllowedOnlyHidesDenials(t *testing.T) {
	failure := errors.New("member lookup failed")
	for _, tc := range []struct {
		check error
		ok    bool
		want  error
	}{{nil, true, nil}, {az.ErrForbidden, false, nil}, {failure, false, failure}} {
		q := Query{d: QueryDeps{Authorization: testAuthorization{tc.check}}}
		ok, err := q.allowed(context.Background(), identity.Principal{}, "task.read", "task")
		if ok != tc.ok || err != tc.want {
			t.Fatal(tc, ok, err)
		}
	}
}
