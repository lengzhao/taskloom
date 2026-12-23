package security_test

import (
	"context"
	az "github.com/lengzhao/taskloom/cap/authorization"
	"testing"
)

func TestAgentSessionLease(t *testing.T) {
	v := newEnv(t)
	s := v.Security
	ctx := context.Background()
	zs, ls := owners(t, v)
	a, err := s.CreateOwnAgent(ctx, zs, "create", "zs", "Forge")
	if err != nil {
		t.Fatal(err)
	}
	user, err := s.IssueOwnCredential(ctx, zs, "personal", "zs", expiry())
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.IssueOwnCredential(ctx, ls, "other", "ls", expiry())
	if err != nil {
		t.Fatal(err)
	}
	long, err := s.IssueOwnAgent(ctx, zs, "long", a, expiry())
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{zs, other.Secret, long.Secret, v.Admin} {
		if _, err := s.OpenAgentSession(ctx, token, "deny", a); err == nil {
			t.Fatal("invalid source accepted")
		}
	}
	lease, err := s.OpenAgentSession(ctx, user.Secret, "open", a)
	if err != nil || !usable(v, lease.Secret) || !usable(v, long.Secret) {
		t.Fatal("issue", err)
	}
	replay, err := s.OpenAgentSession(ctx, user.Secret, "open", a)
	if err != nil || replay.Secret != "" || replay.ID != lease.ID {
		t.Fatal("replay", err)
	}
	renewed, err := s.RenewAgentSession(ctx, user.Secret, "renew", a, lease.ID)
	if err != nil || renewed.ExpiresAt.Before(lease.ExpiresAt) || renewed.Secret != "" || !usable(v, lease.Secret) {
		t.Fatal("renew", err)
	}
	if _, err = s.RenewAgentSession(ctx, user.Secret, "wrong", a, long.ID); err == nil {
		t.Fatal("renewed long term key")
	}
	long, err = s.IssueOwnAgent(ctx, zs, "replace", a, expiry())
	if err != nil || !usable(v, lease.Secret) {
		t.Fatal("independent lease", err)
	}
	if err = s.SetMember(ctx, v.Admin, "disable", az.Member{Tenant: "t", Subject: "zs", Role: "member"}); err != nil || usable(v, lease.Secret) || !usable(v, long.Secret) {
		t.Fatal("owner disabled", err)
	}
	if err = s.SetMember(ctx, v.Admin, "enable", az.Member{Tenant: "t", Subject: "zs", Role: "member", Active: true}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.IssueOwnCredential(ctx, zs, "rotate", "zs", expiry()); err != nil || usable(v, lease.Secret) || !usable(v, long.Secret) {
		t.Fatal("rotate", err)
	}
}
