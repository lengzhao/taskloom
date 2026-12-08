package query

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/skills"
)

// A grant is checked before any read: an expired or re-signed one never
// reaches storage, which is nil here.
func TestGrantSignatureAndExpiry(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	m := &Module{secret: []byte("0123456789abcdef0123456789abcdef"), linkTTL: time.Hour, now: func() time.Time { return now }}
	g := skills.Grant{Tenant: "t", Ref: "r", Subject: "agent", Expires: now.Add(time.Hour)}
	g.Signature = m.sign(g)

	m.now = func() time.Time { return now.Add(time.Hour) }
	if _, _, err := m.OpenGranted(context.Background(), g); !errors.Is(err, identity.ErrUnauthenticated) {
		t.Fatal("expired grant", err)
	}
	other := &Module{secret: []byte("fedcba9876543210fedcba9876543210"), now: func() time.Time { return now }}
	if _, _, err := other.OpenGranted(context.Background(), g); !errors.Is(err, identity.ErrUnauthenticated) {
		t.Fatal("grant from another key", err)
	}
	// Length-prefixed fields: moving a separator changes the signature.
	h := g
	h.Tenant, h.Ref = "t:r", ""
	if m.sign(h) == g.Signature {
		t.Fatal("ambiguous encoding")
	}
}
