package security_test

import (
	"testing"

	"github.com/lengzhao/taskloom/plugins/changes"
	"github.com/lengzhao/taskloom/plugins/directory"
	"github.com/lengzhao/taskloom/plugins/security"
	store "github.com/lengzhao/taskloom/plugins/storage/sql"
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

func fixtureWithStore(t *testing.T) (readers, *security.Service, string, *store.Store) {
	t.Helper()
	env := newEnv(t)
	dir, e := directory.New(directory.Config{}, directory.Deps{Transactions: env.Store, Identity: env.Identity, Authorization: env.Authorization, Members: env.Store})
	if e != nil {
		t.Fatal(e)
	}
	feed, e := changes.New(struct{}{}, changes.Deps{Transactions: env.Store, Identity: env.Identity, Authorization: env.Authorization, Events: env.Store})
	if e != nil {
		t.Fatal(e)
	}
	return readers{dir, feed}, env.Security, env.Admin, env.Store
}
