package taskview

import (
	"context"
	"errors"
	"reflect"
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

// Check the actual dependency type, so widening QueryDeps.Flow to the full
// controller fails even when every configured implementation still builds.
func TestQueryFlowReadOnly(t *testing.T) {
	field, ok := reflect.TypeFor[QueryDeps]().FieldByName("Flow")
	if !ok || field.Type.Kind() != reflect.Interface {
		t.Fatal("expected a flow interface")
	}
	for method := range field.Type.NumMethod() {
		switch name := field.Type.Method(method).Name; name {
		case "Read", "ReadFacts", "CheckSubmit":
		default:
			t.Errorf("unexpected flow capability in query: %s", name)
		}
	}
}
