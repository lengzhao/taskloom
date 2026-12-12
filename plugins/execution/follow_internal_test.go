package execution

import (
	"context"
	"errors"
	"testing"

	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/identity"
)

type assigned struct {
	execution.Store
	subject string
}

func (a assigned) Assignee(context.Context, string, string) (string, error) { return a.subject, nil }

type humans struct{ identity.PrincipalReader }

func (humans) Resolve(_ context.Context, tenant, subject string) (identity.Principal, error) {
	return identity.Principal{Tenant: tenant, ID: subject, Kind: "human"}, nil
}

type memberErr struct {
	az.MemberReader
	m   az.Member
	err error
}

func (r memberErr) GetMember(context.Context, string, string) (az.Member, error) { return r.m, r.err }

// FollowBasis leaves a task whose human handler is no longer a member (or is
// inactive) for someone to reassign, but a failed read is not "no member":
// it fails the command instead of silently keeping the old execution.
func TestFollowBasisSkipsOnlyMissingOrInactiveMembers(t *testing.T) {
	boom := errors.New("db down")
	for name, c := range map[string]struct {
		r    memberErr
		want error
	}{
		"missing":  {memberErr{err: fault.ErrNotFound}, nil},
		"inactive": {memberErr{m: az.Member{Active: false}}, nil},
		"failed":   {memberErr{err: boom}, boom},
	} {
		m := &ExecutionModule{ExecutionDeps{Executions: assigned{subject: "zs"}, Principals: humans{}, Members: c.r}}
		if e := m.FollowBasis(context.Background(), "t", "k"); !errors.Is(e, c.want) || (c.want == nil && e != nil) {
			t.Fatalf("%s: got %v, want %v", name, e, c.want)
		}
	}
}
