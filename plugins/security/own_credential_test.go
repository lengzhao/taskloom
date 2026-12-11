package security_test

import (
	"context"
	"errors"
	"testing"

	az "github.com/lengzhao/taskloom/cap/authorization"
)

func TestIssueOwnCredential(t *testing.T) {
	v := newEnv(t)
	zs, _ := owners(t, v)
	ctx := context.Background()
	exp := expiry()
	a, e := v.Security.IssueOwnCredential(ctx, zs, "i1", "zs", exp)
	if e != nil || a.Secret == "" || a.ID == "" || !usable(v, a.Secret) {
		t.Fatalf("issue %+v %v", a, e)
	}
	b, e := v.Security.IssueOwnCredential(ctx, zs, "i2", "zs", exp)
	if e != nil || b.Secret == "" {
		t.Fatalf("reissue %+v %v", b, e)
	}
	if usable(v, a.Secret) || !usable(v, b.Secret) {
		t.Fatal("old credential must fail, new must work")
	}
	if !usable(v, zs) {
		t.Fatal("login session must survive")
	}
	again, e := v.Security.IssueOwnCredential(ctx, zs, "i2", "zs", exp)
	if e != nil || again.Secret != "" || again.ID != b.ID || !usable(v, b.Secret) {
		t.Fatalf("replay %+v %v", again, e)
	}
}

func TestRevokeOwnCredential(t *testing.T) {
	v := newEnv(t)
	zs, _ := owners(t, v)
	ctx := context.Background()
	c, e := v.Security.IssueOwnCredential(ctx, zs, "i", "zs", expiry())
	if e != nil {
		t.Fatal(e)
	}
	if e = v.Security.RevokeOwnCredential(ctx, zs, "r", "zs"); e != nil {
		t.Fatal(e)
	}
	if usable(v, c.Secret) || !usable(v, zs) {
		t.Fatal("issued credential must fail, session must survive")
	}
}

func TestOwnCredentialRejects(t *testing.T) {
	v := newEnv(t)
	zs, _ := owners(t, v)
	ctx := context.Background()
	if _, e := v.Security.IssueOwnCredential(ctx, zs, "x", "ls", expiry()); !errors.Is(e, az.ErrForbidden) {
		t.Fatalf("other subject: %v", e)
	}
	if e := v.Security.RevokeOwnCredential(ctx, zs, "y", "ls"); !errors.Is(e, az.ErrForbidden) {
		t.Fatalf("revoke other: %v", e)
	}
	mine, _ := v.Security.CreateOwnAgent(ctx, zs, "c", "zs", "mine")
	c, _ := v.Security.IssueOwnAgent(ctx, zs, "i", mine, expiry())
	if _, e := v.Security.IssueOwnCredential(ctx, c.Secret, "z", mine, expiry()); !errors.Is(e, az.ErrForbidden) {
		t.Fatalf("agent: %v", e)
	}
	if e := v.Security.RevokeOwnCredential(ctx, c.Secret, "w", mine); !errors.Is(e, az.ErrForbidden) {
		t.Fatalf("agent revoke: %v", e)
	}
}
