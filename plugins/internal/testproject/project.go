// Package testproject seeds isolated task fixtures without emitting events.
package testproject

import (
	"context"
	"github.com/lengzhao/pluginkit/build"
	"github.com/lengzhao/taskloom/cap/catalog"
	"github.com/lengzhao/taskloom/cap/unitofwork"
	"testing"
)

func Seed(t testing.TB, graph *build.Result, id, owner string, members ...string) {
	t.Helper()
	tx, _ := build.GetByID[unitofwork.Manager](graph, "sql")
	store, _ := build.GetByID[catalog.Store](graph, "sql")
	if err := tx.Do(context.Background(), func(ctx context.Context) error {
		return store.SaveProject(ctx, catalog.Project{Tenant: "t", ID: id, Name: id, Owner: owner, Members: members, Version: 1})
	}); err != nil {
		t.Fatal(err)
	}
}
