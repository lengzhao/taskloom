// Package vouched lets a trusted integration act as a verified human member
// through short-lived in-memory tokens. Membership and permissions stay with
// the access layer; this plugin only proves who the person is.
package vouched

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/lengzhao/pluginkit"
	"github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/identity"
)

const (
	prefix = "vch_"
	ttl    = 60 * time.Second
)

type Deps struct {
	Inner      identity.Authenticator   `json:"inner"`
	Principals identity.PrincipalReader `json:"principals"`
}

type entry struct {
	principal identity.Principal
	expires   time.Time
}

type Service struct {
	d       Deps
	now     func() time.Time
	mu      sync.Mutex
	entries map[string]entry
}

func init() {
	pluginkit.Register("identity/vouched", func(_ struct{}, d Deps) (*Service, error) { return New(d) })
}

func New(d Deps) (*Service, error) {
	if d.Inner == nil || d.Principals == nil {
		return nil, errors.New("vouched identity requires inner authenticator and principals")
	}
	return &Service{d: d, now: time.Now, entries: map[string]entry{}}, nil
}

// Vouch issues a token that authenticates as the human subject, marked with via.
// The caller must release it when done; it expires after 60 seconds regardless.
func (s *Service) Vouch(ctx context.Context, tenant, subject, via string) (string, func(), error) {
	if via == "" {
		return "", nil, errors.New("vouch source required")
	}
	p, err := s.d.Principals.Resolve(ctx, tenant, subject)
	if err != nil {
		return "", nil, err
	}
	if p.Kind != "human" {
		return "", nil, authorization.ErrForbidden
	}
	raw := make([]byte, 32)
	if _, err = rand.Read(raw); err != nil {
		return "", nil, err
	}
	token := prefix + hex.EncodeToString(raw)
	p.Via = via
	p.CredentialID = ""
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, e := range s.entries {
		if !e.expires.After(now) {
			delete(s.entries, k)
		}
	}
	s.entries[token] = entry{principal: p, expires: now.Add(ttl)}
	return token, func() {
		s.mu.Lock()
		delete(s.entries, token)
		s.mu.Unlock()
	}, nil
}

func (s *Service) Authenticate(ctx context.Context, secret string) (identity.Principal, error) {
	if !strings.HasPrefix(secret, prefix) {
		return s.d.Inner.Authenticate(ctx, secret)
	}
	s.mu.Lock()
	e, ok := s.entries[secret]
	s.mu.Unlock()
	if !ok || !e.expires.After(s.now()) {
		return identity.Principal{}, identity.ErrUnauthenticated
	}
	return e.principal, nil
}
