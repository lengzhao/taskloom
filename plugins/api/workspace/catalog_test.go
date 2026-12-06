package workspace_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/lengzhao/pluginkit/build"
	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/catalog"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/lifecycle"
	"github.com/lengzhao/taskloom/cap/record"
	cs "github.com/lengzhao/taskloom/cap/security"
	api "github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/cap/taskview"
	"github.com/lengzhao/taskloom/cap/unitofwork"
	"github.com/lengzhao/taskloom/plugins/security"
	"github.com/lengzhao/taskloom/runtime/config"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestWorkspaceProjectsLifecycle(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	overlay := filepath.Join(dir, "config.json")
	raw, _ := json.Marshal(map[string]any{"sql": map[string]any{"config": map[string]any{"dsn": filepath.Join(dir, "db")}}})
	if e := os.WriteFile(overlay, raw, 0600); e != nil {
		t.Fatal(e)
	}
	_, graph, e := config.BuildFiles(ctx, "../../../base.yaml", overlay)
	if e != nil {
		t.Fatal(e)
	}
	storage, _ := build.GetByID[lifecycle.Resource](graph, "sql")
	if e = storage.Open(ctx); e != nil {
		t.Fatal(e)
	}
	defer storage.Close(ctx)
	sec, _ := build.GetByID[*security.Service](graph, "security")
	if e := sec.Bootstrap(ctx, security.AdminInput{Tenant: "t", Subject: "admin", Operator: "test", Reason: "test", Password: "AdminPassword123!"}); e != nil {
		t.Fatal(e)
	}
	admin, e := sec.Login(ctx, cs.LoginInput{Tenant: "t", Username: "admin", Password: "AdminPassword123!"})
	if e != nil {
		t.Fatal(e)
	}
	if e = sec.CreateUser(ctx, admin.Secret, "user", cs.UserInput{Tenant: "t", Username: "alice", Password: "test-password-123"}); e != nil {
		t.Fatal(e)
	}
	alice, e := sec.Login(ctx, cs.LoginInput{Tenant: "t", Username: "alice", Password: "test-password-123"})
	if e != nil {
		t.Fatal(e)
	}
	mux, _ := build.GetByID[http.Handler](graph, "http")
	call := func(token, method, path, key string, body any, code int) []byte {
		t.Helper()
		b, _ := json.Marshal(body)
		r := httptest.NewRequest(method, "/v1"+path, bytes.NewReader(b))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Origin", "http://127.0.0.1:8080")
		r.Header.Set("X-Taskloom-Request", "1")
		r.Header.Set("Idempotency-Key", key)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != code {
			t.Fatalf("%s %s: got %d want %d: %s", method, path, w.Code, code, w.Body.String())
		}
		return w.Body.Bytes()
	}
	call("", "GET", "/space", "", nil, 401)
	var space catalog.Space
	json.Unmarshal(call(admin.Secret, "GET", "/space", "", nil, 200), &space)
	if space.Version != 0 || space.Name != "t" {
		t.Fatal(space)
	}
	edit := catalog.SpaceEdit{Name: "Engineering", ExpectedVersion: 0}
	call(alice.Secret, "PATCH", "/space", "s1", edit, 403)
	first := call(admin.Secret, "PATCH", "/space", "s1", edit, 200)
	if !bytes.Equal(first, call(admin.Secret, "PATCH", "/space", "s1", edit, 200)) {
		t.Fatal("space replay changed")
	}
	call(admin.Secret, "PATCH", "/space", "s2", edit, 409)
	var project catalog.Project
	in := catalog.ProjectEdit{Name: "Launch", Owner: "alice"}
	json.Unmarshal(call(alice.Secret, "POST", "/projects", "p1", in, 200), &project)
	var replay catalog.Project
	json.Unmarshal(call(alice.Secret, "POST", "/projects", "p1", in, 200), &replay)
	if project.ID == "" || replay.ID != project.ID {
		t.Fatal("project replay")
	}
	var other catalog.Project
	json.Unmarshal(call(admin.Secret, "POST", "/projects", "p2", catalog.ProjectEdit{Name: "Admin project"}, 200), &other)
	call(alice.Secret, "PATCH", "/projects/"+other.ID, "denied", catalog.ProjectEdit{Name: "Steal", Owner: "alice", ExpectedVersion: 1}, 403)
	var task taskview.View
	json.Unmarshal(call(alice.Secret, "POST", "/tasks", "t1", api.Create{Title: "Visible", ProjectID: project.ID}, 200), &task)
	call(admin.Secret, "POST", "/tasks", "hidden", api.Create{Title: "Admin private"}, 200)
	// A project shares its tasks with its owner: the admin's filed task is visible to alice.
	call(admin.Secret, "POST", "/tasks", "filed", api.Create{Title: "Admin filed", ProjectID: project.ID}, 200)
	var visible []taskview.Summary
	json.Unmarshal(call(alice.Secret, "GET", "/tasks", "", nil, 200), &visible)
	if len(visible) != 2 {
		t.Fatalf("project shares %d tasks, want 2", len(visible))
	}
	// Filing shares the task, so alice cannot file into a project she is not in.
	call(alice.Secret, "POST", "/tasks/"+task.Task.ID+"/project", "move-denied", api.ProjectMove{ProjectID: other.ID}, 403)
	call(admin.Secret, "POST", "/tasks/"+task.Task.ID+"/project", "move", api.ProjectMove{ProjectID: other.ID}, 200)
	var moved taskview.View
	json.Unmarshal(call(alice.Secret, "GET", "/tasks/"+task.Task.ID, "", nil, 200), &moved)
	if moved.Task.BasisVersion != task.Task.BasisVersion || !reflect.DeepEqual(moved.Position, task.Position) || moved.Task.ProjectID != other.ID {
		t.Fatal("move changed workflow/basis")
	}
	archive := catalog.ProjectEdit{Name: other.Name, Owner: other.Owner, Archived: true, ExpectedVersion: 1}
	call(admin.Secret, "PATCH", "/projects/"+other.ID, "archive", archive, 200)
	call(alice.Secret, "POST", "/tasks", "archived", api.Create{Title: "No", ProjectID: other.ID}, 409)
	call(alice.Secret, "POST", "/tasks/"+task.Task.ID+"/project", "out", api.ProjectMove{}, 200)
	call(admin.Secret, "PATCH", "/projects/"+other.ID, "stale-project", archive, 409)
	archive.Archived = false
	archive.ExpectedVersion = 2
	call(admin.Secret, "PATCH", "/projects/"+other.ID, "restore", archive, 200)
	// Concurrent edits of one project cannot silently overwrite each other.
	svc, _ := build.GetByID[catalog.Service](graph, "catalog")
	concurrent, e := svc.SaveProject(ctx, admin.Secret, "race-create", catalog.ProjectEdit{Name: "Race"})
	if e != nil {
		t.Fatal(e)
	}
	errs := make(chan error, 2)
	for _, key := range []string{"race-a", "race-b"} {
		go func(key string) {
			_, err := svc.SaveProject(ctx, admin.Secret, key, catalog.ProjectEdit{ID: concurrent, Name: key, Owner: "admin", ExpectedVersion: 1})
			errs <- err
		}(key)
	}
	wins, conflicts := 0, 0
	for i := 0; i < 2; i++ {
		err := <-errs
		if err == nil {
			wins++
		} else if errors.Is(err, fault.ErrConflict) {
			conflicts++
		} else {
			t.Fatal(err)
		}
	}
	if wins != 1 || conflicts != 1 {
		t.Fatalf("concurrent edits: wins=%d conflicts=%d", wins, conflicts)
	}
	// Receipts keep only the identifier: replaying the create returns the same
	// ID, and reading it shows the edit that won, not the state at creation.
	replayed, e := svc.SaveProject(ctx, admin.Secret, "race-create", catalog.ProjectEdit{Name: "Race"})
	if e != nil || replayed != concurrent {
		t.Fatal("replay changed the project ID", replayed, e)
	}
	if now, e := svc.Project(ctx, admin.Secret, replayed); e != nil || now.Version != 2 || now.Name == "Race" {
		t.Fatal("current project not visible after replay", now, e)
	}
	receipts, _ := build.GetByID[record.Receipts](graph, "sql")
	for op, key := range map[string]string{"project.create": "race-create", "space.edit": "s1"} {
		stored, e := receipts.FindReceipt(ctx, record.RequestKey{Tenant: "t", Subject: "admin", Operation: op, Key: key})
		if e != nil {
			t.Fatal(op, e)
		}
		if bytes.Contains(stored.Result, []byte("Name")) || bytes.Contains(stored.Result, []byte("Version")) {
			t.Fatal("receipt stores derivable facts", op, string(stored.Result))
		}
	}
	// A project belonging to another tenant is neither listed nor usable as a task reference.
	store, _ := build.GetByID[catalog.Store](graph, "sql")
	tx, _ := build.GetByID[unitofwork.Manager](graph, "sql")
	if e = tx.Do(ctx, func(ctx context.Context) error {
		return store.SaveProject(ctx, catalog.Project{Tenant: "other", ID: "foreign", Name: "Hidden", Owner: "admin", Version: 1})
	}); e != nil {
		t.Fatal(e)
	}
	call(alice.Secret, "POST", "/tasks", "foreign", api.Create{Title: "No", ProjectID: "foreign"}, 404)
	if bytes.Contains(call(alice.Secret, "GET", "/projects", "", nil, 200), []byte("foreign")) {
		t.Fatal("foreign project leaked")
	}
	// Revocation still applies before an idempotent replay.
	if e = sec.SetMember(ctx, admin.Secret, "disable", az.Member{Tenant: "t", Subject: "alice", Role: "member", Active: false}); e != nil {
		t.Fatal(e)
	}
	call(alice.Secret, "POST", "/projects", "p1", in, 403)
	call(alice.Secret, "GET", "/projects", "", nil, 403)
	// Agents can read catalog metadata but never mutate projects.
	if e = sec.Create(ctx, admin.Secret, "agent", identity.Principal{Tenant: "t", ID: "agent", Kind: "agent", OwnerID: "admin"}); e != nil {
		t.Fatal(e)
	}
	agent, e := sec.Issue(ctx, admin.Secret, "agent", cs.IssueInput{Tenant: "t", Subject: "agent", ExpiresAt: time.Now().Add(time.Hour)})
	if e != nil {
		t.Fatal(e)
	}
	call(agent.Secret, "POST", "/projects", "agent-create", in, 403)
}
