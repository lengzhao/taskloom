package vouched

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/identity"
)

type innerStub struct{ calls int }

func (i *innerStub) Authenticate(_ context.Context, s string) (identity.Principal, error) {
	i.calls++
	return identity.Principal{Tenant: "t", ID: "inner:" + s}, nil
}

type readerStub map[string]identity.Principal

func (r readerStub) Resolve(_ context.Context, tenant, subject string) (identity.Principal, error) {
	p, ok := r[tenant+"/"+subject]
	if !ok {
		return identity.Principal{}, fault.ErrNotFound
	}
	return p, nil
}

func newSvc(t *testing.T) (*Service, *innerStub, *time.Time) {
	t.Helper()
	inner := &innerStub{}
	s, err := New(Deps{Inner: inner, Principals: readerStub{
		"t/lark:u1": {Tenant: "t", ID: "lark:u1", Kind: "human"},
		"t/bot":     {Tenant: "t", ID: "bot", Kind: "agent"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1000, 0)
	s.now = func() time.Time { return now }
	return s, inner, &now
}

func TestVouchedTokenAuthenticatesAsThePersonWithVia(t *testing.T) {
	s, _, _ := newSvc(t)
	tok, _, err := s.Vouch(context.Background(), "t", "lark:u1", "lark")
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.Authenticate(context.Background(), tok)
	want := identity.Principal{Tenant: "t", ID: "lark:u1", Kind: "human", Via: "lark"}
	if err != nil || p != want || p.CredentialID != "" {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestReleasedOrExpiredTokenIsRejected(t *testing.T) {
	s, _, now := newSvc(t)
	ctx := context.Background()
	tok, release, _ := s.Vouch(ctx, "t", "lark:u1", "lark")
	release()
	release()
	if _, err := s.Authenticate(ctx, tok); !errors.Is(err, identity.ErrUnauthenticated) {
		t.Fatal(err)
	}
	tok, _, _ = s.Vouch(ctx, "t", "lark:u1", "lark")
	*now = now.Add(61 * time.Second)
	if _, err := s.Authenticate(ctx, tok); !errors.Is(err, identity.ErrUnauthenticated) {
		t.Fatal(err)
	}
}

func TestUnknownTokensFallThroughToInner(t *testing.T) {
	s, inner, _ := newSvc(t)
	ctx := context.Background()
	p, err := s.Authenticate(ctx, "plain-secret")
	if err != nil || p.ID != "inner:plain-secret" || inner.calls != 1 {
		t.Fatalf("%+v %v %d", p, err, inner.calls)
	}
	if _, err = s.Authenticate(ctx, "vch_unknown"); !errors.Is(err, identity.ErrUnauthenticated) || inner.calls != 1 {
		t.Fatalf("%v %d", err, inner.calls)
	}
	tok, _, _ := s.Vouch(ctx, "t", "lark:u1", "lark")
	if !strings.HasPrefix(tok, "vch_") || len(tok) != 4+64 {
		t.Fatal(tok)
	}
}

func TestOnlyPeopleAreVouched(t *testing.T) {
	s, _, _ := newSvc(t)
	if _, _, err := s.Vouch(context.Background(), "t", "bot", "lark"); !errors.Is(err, authorization.ErrForbidden) {
		t.Fatal(err)
	}
	if _, _, err := s.Vouch(context.Background(), "t", "ghost", "lark"); !errors.Is(err, fault.ErrNotFound) {
		t.Fatal(err)
	}
}
