// Package securitytest builds, for tests, a tenant "t" on a temporary SQLite
// store with administrator "u", wired to the real identity, access, command
// lifecycle and security modules.
package securitytest

import (
	"context"
	"path/filepath"
	"testing"

	capsecurity "github.com/lengzhao/taskloom/cap/security"
	access "github.com/lengzhao/taskloom/plugins/access/default"
	local "github.com/lengzhao/taskloom/plugins/identity/local"
	"github.com/lengzhao/taskloom/plugins/security"
	store "github.com/lengzhao/taskloom/plugins/storage/sql"
	"github.com/lengzhao/taskloom/runtime/command"
)

// Password is the administrator's and, by convention, test users' password.
const Password = "AdminPassword123!"

type Env struct {
	Store         *store.Store
	Identity      *local.Service
	Authorization *access.Service
	Commands      *command.Runner
	Security      *security.Service
	// Admin is the session credential of administrator "u" of tenant "t".
	Admin string
}

// New opens the store (closed when the test ends) and bootstraps the tenant.
func New(t testing.TB) Env {
	t.Helper()
	ctx := context.Background()
	s, e := store.New(store.Config{DSN: filepath.Join(t.TempDir(), "db")})
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Open(ctx); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s.Close(ctx) })
	id, e := local.New(local.Deps{Store: s})
	if e != nil {
		t.Fatal(e)
	}
	az, e := access.New(access.Deps{Store: s, Tasks: s, Projects: s})
	if e != nil {
		t.Fatal(e)
	}
	r, e := command.New(command.Deps{Transactions: s, Identity: id, Authorization: az, Requests: s, Audit: s})
	if e != nil {
		t.Fatal(e)
	}
	sec := security.New(security.Deps{Passwords: s, Commands: r, Transactions: s, Principals: s, Credentials: s, Bootstrap: s, Members: s, Audit: s, Events: s})
	if e = sec.Bootstrap(ctx, security.AdminInput{Tenant: "t", Subject: "u", Operator: "test", Reason: "test", Password: Password}); e != nil {
		t.Fatal(e)
	}
	issued, e := sec.Login(ctx, capsecurity.LoginInput{Tenant: "t", Username: "u", Password: Password})
	if e != nil {
		t.Fatal(e)
	}
	return Env{Store: s, Identity: id, Authorization: az, Commands: r, Security: sec, Admin: issued.Secret}
}
