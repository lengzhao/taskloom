package security_test

import (
	"context"
	"path/filepath"
	"testing"

	capsecurity "github.com/lengzhao/taskloom/cap/security"
	access "github.com/lengzhao/taskloom/plugins/access/default"
	"github.com/lengzhao/taskloom/plugins/changes"
	"github.com/lengzhao/taskloom/plugins/directory"
	local "github.com/lengzhao/taskloom/plugins/identity/local"
	"github.com/lengzhao/taskloom/plugins/security"
	store "github.com/lengzhao/taskloom/plugins/storage/sql"
	"github.com/lengzhao/taskloom/runtime/command"
)

// readers reads back what security commands changed: the member directory,
// the caller's own identity and the change feed.
type readers struct {
	*directoryModule
	*changesModule
}

type (
	directoryModule = directory.Module
	changesModule   = changes.Module
)

func fixture(t *testing.T) (readers, *security.Service, string) {
	r, sec, admin, _ := fixtureWithStore(t)
	return r, sec, admin
}

// fixtureWithStore bootstraps tenant "t" with administrator "u" and returns
// the administrator's session credential.
func fixtureWithStore(t *testing.T) (readers, *security.Service, string, *store.Store) {
	t.Helper()
	s, e := store.New(store.Config{DSN: filepath.Join(t.TempDir(), "db")})
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Open(context.Background()); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s.Close(context.Background()) })
	id, _ := local.New(local.Deps{Store: s})
	az, _ := access.New(access.Deps{Store: s, Tasks: s, Projects: s})
	r, _ := command.New(command.Deps{Transactions: s, Identity: id, Authorization: az, Requests: s, Audit: s})
	sec := security.New(security.Deps{Passwords: s, Commands: r, Transactions: s, Principals: s, Credentials: s, Bootstrap: s, Members: s, Audit: s, Events: s})
	if e := sec.Bootstrap(context.Background(), security.AdminInput{Tenant: "t", Subject: "u", Operator: "test", Reason: "test", Password: "AdminPassword123!"}); e != nil {
		t.Fatal(e)
	}
	issued, e := sec.Login(context.Background(), capsecurity.LoginInput{Tenant: "t", Username: "u", Password: "AdminPassword123!"})
	if e != nil {
		t.Fatal(e)
	}
	dir, e := directory.New(struct{}{}, directory.Deps{Transactions: s, Identity: id, Authorization: az, Members: s})
	if e != nil {
		t.Fatal(e)
	}
	feed, e := changes.New(struct{}{}, changes.Deps{Transactions: s, Identity: id, Authorization: az, Events: s})
	if e != nil {
		t.Fatal(e)
	}
	return readers{dir, feed}, sec, issued.Secret, s
}
