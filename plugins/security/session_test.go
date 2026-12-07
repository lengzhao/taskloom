package security_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"

	capsecurity "github.com/lengzhao/taskloom/cap/security"
	"github.com/lengzhao/taskloom/plugins/security"
)

func TestSessionLifetimeDefaultsToThirtyDays(t *testing.T) {
	e := newEnv(t)
	issued, err := e.Security.Login(context.Background(), capsecurity.LoginInput{Tenant: "t", Username: "u", Password: testPassword})
	if err != nil {
		t.Fatal(err)
	}
	want := time.Now().Add(30 * 24 * time.Hour)
	if d := want.Sub(issued.ExpiresAt); d < 0 || d > time.Minute {
		t.Fatalf("expires = %v, want about %v", issued.ExpiresAt, want)
	}
	sum := sha256.Sum256([]byte(issued.Secret))
	c, err := e.Store.FindCredential(context.Background(), hex.EncodeToString(sum[:]))
	if err != nil || !c.ExpiresAt.Equal(issued.ExpiresAt) {
		t.Fatalf("stored expiry = %v %v, issued %v", c.ExpiresAt, err, issued.ExpiresAt)
	}
}

func TestSessionLifetimeConfig(t *testing.T) {
	for _, v := range []string{"x", "0s", "30s", "8641h"} {
		if _, err := security.New(security.Config{SessionLifetime: v}, security.Deps{}); err == nil {
			t.Fatalf("sessionLifetime %q accepted", v)
		}
	}
	if _, err := security.New(security.Config{SessionLifetime: "12h"}, security.Deps{}); err != nil {
		t.Fatal(err)
	}
}
