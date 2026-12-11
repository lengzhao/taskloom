package task_test

import (
	"encoding/json"

	"github.com/lengzhao/taskloom/cap/plan"

	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/lengzhao/taskloom/cap/record"
	capsecurity "github.com/lengzhao/taskloom/cap/security"

	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/identity"
	api "github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/cap/taskview"
	changes "github.com/lengzhao/taskloom/plugins/changes"
	flow "github.com/lengzhao/taskloom/plugins/flow"
	"github.com/lengzhao/taskloom/plugins/security"
	store "github.com/lengzhao/taskloom/plugins/storage/sql"
	tasks "github.com/lengzhao/taskloom/plugins/task"
	viewplugin "github.com/lengzhao/taskloom/plugins/taskview"
)

// noExecutor stands in for the execution module; these tests cover human
// comments and create no subtasks.
type noExecutor struct{}

func (noExecutor) RecordProgress(context.Context, identity.Principal, string, string) error {
	return nil
}
func (noExecutor) Hold(context.Context, identity.Principal, string, string) (execution.Execution, error) {
	return execution.Execution{}, fault.ErrConflict
}
func (noExecutor) Follow(context.Context, execution.Execution) error { return fault.ErrConflict }

// noAssigner stands in for the execution module; these tests assign nothing.
type noAssigner struct{}

func (noAssigner) AssignCreated(context.Context, string, string, string, string) error {
	return fault.ErrInput
}
func (noAssigner) FollowBasis(context.Context, string, string) error { return nil }

// noPlacer stands in for the plan module; these tests create no subtasks.
type noPlacer struct{}

func (noPlacer) Apply(context.Context, identity.Principal, plan.Placement) error {
	return fault.ErrInput
}

// readBack answers Create and Edit with current facts, as the HTTP API does:
// commands return only a Ref, the same Ref their receipt stores. Reads go
// through the task view, the one read path the API serves.
// It also carries the change feed, which these tests read to see that task
// commands announce their changes.
type readBack struct {
	*tasks.Service
	*changes.Module
	q *viewplugin.Query
}

func (r readBack) Get(ctx context.Context, token, id string, before int64) (taskview.View, error) {
	return r.q.Read(ctx, token, id, taskview.TimelineFilter{Before: before})
}
func (r readBack) List(ctx context.Context, token string, ids []string) ([]taskview.Summary, error) {
	rows, _, e := r.q.List(ctx, token, taskview.ListFilter{IDs: ids})
	return rows, e
}

func (r readBack) Create(ctx context.Context, token, key string, in api.Create) (taskview.View, error) {
	ref, e := r.Service.Create(ctx, token, key, in)
	return r.read(ctx, token, ref, e)
}
func (r readBack) Edit(ctx context.Context, token, key string, in api.Edit) (taskview.View, error) {
	ref, e := r.Service.Edit(ctx, token, key, in)
	return r.read(ctx, token, ref, e)
}
func (r readBack) read(ctx context.Context, token string, ref api.Ref, e error) (taskview.View, error) {
	if e != nil {
		return taskview.View{}, e
	}
	return r.Get(ctx, token, ref.TaskID, 0)
}

func fixture(t *testing.T) (readBack, *security.Service, string) {
	svc, sec, token, _ := fixtureWithStore(t)
	return svc, sec, token
}
func fixtureWithStore(t *testing.T) (readBack, *security.Service, string, *store.Store) {
	t.Helper()
	env := newEnv(t)
	s, id, az := env.Store, env.Identity, env.Authorization
	f, e := flow.New(flow.Config{}, flow.Deps{Positions: s, Results: s, Reviews: s, Questions: s, Commits: s, Plan: s})
	if e != nil {
		t.Fatal(e)
	}
	inner, e := tasks.New(tasks.Deps{Catalog: s, Tasks: s, Commits: s, Flow: f, Identity: id, Authorization: az, Commands: env.Commands, Events: s, Members: s, Participants: s, Executor: noExecutor{}, Placer: noPlacer{}, Assigner: noAssigner{}})
	if e != nil {
		t.Fatal(e)
	}
	q, e := viewplugin.NewQuery(viewplugin.QueryDeps{Commits: s, Transactions: s, Tasks: s, Flow: f, Executions: s, Results: s, Reviews: s, Identity: id, Authorization: az, Questions: s, Plan: s, Participants: s, Agents: s})
	if e != nil {
		t.Fatal(e)
	}
	feed, e := changes.New(struct{}{}, changes.Deps{Transactions: s, Identity: id, Authorization: az, Events: s})
	if e != nil {
		t.Fatal(e)
	}
	return readBack{inner, feed, q}, env.Security, env.Admin, s
}

func TestCreateReadCommitEditAndRevoke(t *testing.T) {
	s, sec, token := fixture(t)
	ctx := context.Background()

	start, e := s.Changes(ctx, token, "")
	if e != nil {
		t.Fatal(e)
	}
	d, e := s.Create(ctx, token, "create", api.Create{Title: "目标", Goal: "初稿"})
	if e != nil {
		t.Fatal(e)
	}
	if d.Position.RoundID == "" || d.Position.State != "executing" || d.Position.Waiting != "等待负责人分配处理人" {
		t.Fatalf("position %+v", d.Position)
	}
	again, e := s.Create(ctx, token, "create", api.Create{Title: "目标", Goal: "初稿"})
	if e != nil || again.Task.ID != d.Task.ID {
		t.Fatal("idempotency", e)
	}
	c, e := s.Comment(ctx, token, "comment", api.Comment{TaskID: d.Task.ID, Body: "初始"})
	if e != nil {
		t.Fatal(e)
	}
	_, e = s.Comment(ctx, token, "correction", api.Comment{TaskID: d.Task.ID, Body: "更正", RefID: c.CommitID})
	if e != nil {
		t.Fatal(e)
	}
	got, e := s.Get(ctx, token, d.Task.ID, 0)
	if e != nil || len(got.Commits) != 3 || got.Task.BasisVersion != 1 {
		t.Fatalf("get %+v %v", got, e)
	}
	edited, e := s.Edit(ctx, token, "edit", api.Edit{TaskID: d.Task.ID, Goal: "交付", Criteria: "通过", BasisVersion: 1})
	if e != nil || edited.Task.BasisVersion != 2 || edited.Position.RoundID != d.Position.RoundID {
		t.Fatal("edit", e)
	}
	if _, e = s.Edit(ctx, token, "stale", api.Edit{TaskID: d.Task.ID, Goal: "stale", BasisVersion: 1}); !errors.Is(e, fault.ErrConflict) {
		t.Fatal("stale", e)
	}
	// Saving the same text is a no-op: no new version and no timeline entry.
	same, e := s.Edit(ctx, token, "same", api.Edit{TaskID: d.Task.ID, Goal: "交付", Criteria: "通过", BasisVersion: 2})
	if e != nil || same.Task.BasisVersion != 2 || len(same.Commits) != len(edited.Commits) {
		t.Fatal("unchanged edit advanced the basis", same.Task.BasisVersion, len(same.Commits), len(edited.Commits), e)
	}
	page, e := s.Changes(ctx, token, start.Cursor)
	if e != nil || len(page.Changes) < 4 {
		t.Fatalf("changes %+v %v", page, e)
	}
	if e = sec.CreateUser(ctx, token, "second-admin", capsecurity.UserInput{Tenant: "t", Username: "admin2", Password: "UserPassword123!"}); e != nil {
		t.Fatal(e)
	}
	if e = sec.SetMember(ctx, token, "promote", az.Member{Tenant: "t", Subject: "admin2", Role: "admin", Active: true}); e != nil {
		t.Fatal(e)
	}
	second, e := sec.Login(ctx, capsecurity.LoginInput{Tenant: "t", Username: "admin2", Password: "UserPassword123!"})
	if e != nil {
		t.Fatal(e)
	}
	if e = sec.SetMember(ctx, second.Secret, "deactivate", az.Member{Tenant: "t", Subject: "u", Role: "member", Active: false}); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Comment(ctx, token, "comment", api.Comment{TaskID: d.Task.ID, Body: "初始"}); !errors.Is(e, az.ErrForbidden) {
		t.Fatal("revoked replay", e)
	}
	list, e := s.List(ctx, token, nil)
	if !errors.Is(e, az.ErrForbidden) || len(list) != 0 {
		t.Fatal("revoked list", e)
	}
	page, e = s.Changes(ctx, token, start.Cursor)
	if !errors.Is(e, az.ErrForbidden) {
		t.Fatal("revoked changes", page, e)
	}
}
func TestConcurrentCreateAndSharedCursorIsReauthorized(t *testing.T) {
	s, sec, token := fixture(t)
	ctx := context.Background()

	ids := make(chan string, 6)
	errs := make(chan error, 6)
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d, e := s.Create(ctx, token, "same", api.Create{Title: "one", Goal: "g"})
			ids <- d.Task.ID
			errs <- e
		}()
	}
	wg.Wait()
	close(ids)
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	first := ""
	for id := range ids {
		if first == "" {
			first = id
		}
		if first != id {
			t.Fatal("duplicate tasks")
		}
	}
	if e := sec.CreateUser(ctx, token, "user", capsecurity.UserInput{Tenant: "t", Username: "v", Password: "UserPassword123!"}); e != nil {
		t.Fatal(e)
	}
	issued, e := sec.Login(ctx, capsecurity.LoginInput{Tenant: "t", Username: "v", Password: "UserPassword123!"})
	if e != nil {
		t.Fatal(e)
	}
	page, e := s.Changes(ctx, token, "")
	if e != nil {
		t.Fatal(e)
	}
	// A cursor is only a position: another subject reusing it sees only what it may read.
	if _, e = s.Comment(ctx, token, "after-cursor", api.Comment{TaskID: first, Body: "private"}); e != nil {
		t.Fatal(e)
	}
	other, e := s.Changes(ctx, issued.Secret, page.Cursor)
	if e != nil {
		t.Fatal(e)
	}
	for _, c := range other.Changes {
		if c.TaskID == first {
			t.Fatal("cursor leaked an unreadable task")
		}
	}
	if _, e = s.Changes(ctx, issued.Secret, "not-a-cursor"); !errors.Is(e, fault.ErrInput) {
		t.Fatal("invalid cursor", e)
	}
	if _, e = s.Get(ctx, issued.Secret, first, 0); !errors.Is(e, az.ErrForbidden) {
		t.Fatal("read", e)
	}
}

func TestCommitPaginationAndForeignReference(t *testing.T) {
	s, _, token := fixture(t)
	ctx := context.Background()

	a, e := s.Create(ctx, token, "a", api.Create{Title: "a", Goal: "g"})
	if e != nil {
		t.Fatal(e)
	}
	b, e := s.Create(ctx, token, "b", api.Create{Title: "b", Goal: "g"})
	if e != nil {
		t.Fatal(e)
	}
	foreign, e := s.Comment(ctx, token, "foreign", api.Comment{TaskID: b.Task.ID, Body: "other task"})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.Comment(ctx, token, "bad-ref", api.Comment{TaskID: a.Task.ID, Body: "wrong", RefID: foreign.CommitID}); !errors.Is(e, fault.ErrNotFound) {
		t.Fatal("foreign ref", e)
	}
	for i := 0; i < 103; i++ {
		if _, e = s.Comment(ctx, token, fmt.Sprintf("c%d", i), api.Comment{TaskID: a.Task.ID, Body: "page"}); e != nil {
			t.Fatal(e)
		}
	}
	// The view shows the newest page; earlier pages are read backwards.
	first, e := s.Get(ctx, token, a.Task.ID, 0)
	if e != nil || len(first.Commits) != 100 || !first.Earlier || first.Commits[0].Sequence >= first.Commits[99].Sequence {
		t.Fatal("newest page", len(first.Commits), first.Earlier, e)
	}
	next, e := s.Get(ctx, token, a.Task.ID, first.Commits[0].Sequence)
	if e != nil || len(next.Commits) != 4 || next.Earlier || next.Commits[0].Kind != "task.created" || next.Commits[3].Sequence >= first.Commits[0].Sequence {
		t.Fatal("earlier page", len(next.Commits), next.Earlier, e)
	}
}

func TestMembershipOwnerParticipantsAndImmediateRemoval(t *testing.T) {
	s, sec, admin := fixture(t)
	ctx := context.Background()
	createUser := func(name string) string {
		t.Helper()
		if e := sec.CreateUser(ctx, admin, "create-"+name, capsecurity.UserInput{Tenant: "t", Username: name, Password: "UserPassword123!"}); e != nil {
			t.Fatal(e)
		}
		issued, e := sec.Login(ctx, capsecurity.LoginInput{Tenant: "t", Username: name, Password: "UserPassword123!"})
		if e != nil {
			t.Fatal(e)
		}
		return issued.Secret
	}
	owner := createUser("owner")
	participant := createUser("participant")
	outsider := createUser("outsider")
	d, e := s.Create(ctx, owner, "create", api.Create{Title: "owner task", Goal: "g"})
	if e != nil {
		t.Fatal(e)
	}
	if d.Task.Owner != "owner" {
		t.Fatal("owner not bound")
	}
	if _, e = s.Get(ctx, outsider, d.Task.ID, 0); !errors.Is(e, az.ErrForbidden) {
		t.Fatal("unrelated member read", e)
	}
	in := api.Participation{TaskID: d.Task.ID, Subject: "participant", Present: true}
	if e = s.SetParticipant(ctx, owner, "join", in); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Get(ctx, participant, d.Task.ID, 0); e != nil {
		t.Fatal(e)
	}
	comment := api.Comment{TaskID: d.Task.ID, Body: "participant comment"}
	if _, e = s.Comment(ctx, participant, "comment", comment); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Edit(ctx, participant, "edit", api.Edit{TaskID: d.Task.ID, Goal: "steal", BasisVersion: 1}); !errors.Is(e, az.ErrForbidden) {
		t.Fatal("participant edited", e)
	}
	if _, e = s.Service.Rename(ctx, participant, "rename", api.Rename{TaskID: d.Task.ID, Title: "steal", SeenTitle: d.Task.Title}); !errors.Is(e, az.ErrForbidden) {
		t.Fatal("participant renamed", e)
	}
	if e = s.SetParticipant(ctx, participant, "self-add", api.Participation{TaskID: d.Task.ID, Subject: "outsider", Present: true}); !errors.Is(e, az.ErrForbidden) {
		t.Fatal("participant delegated", e)
	}
	start, e := s.Changes(ctx, participant, "")
	if e != nil {
		t.Fatal(e)
	}
	in.Present = false
	if e = s.SetParticipant(ctx, owner, "remove", in); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Comment(ctx, participant, "comment", comment); !errors.Is(e, az.ErrForbidden) {
		t.Fatal("removed replay", e)
	}
	page, e := s.Changes(ctx, participant, start.Cursor)
	if e != nil {
		t.Fatal(e)
	}
	for _, c := range page.Changes {
		if c.TaskID != "" {
			t.Fatal("removed change leaked")
		}
	}
	in.Present = true
	if e = s.SetParticipant(ctx, owner, "rejoin", in); e != nil {
		t.Fatal(e)
	}
	if e = sec.SetMember(ctx, admin, "disable", az.Member{Tenant: "t", Subject: "participant", Role: "member", Active: false}); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Get(ctx, participant, d.Task.ID, 0); !errors.Is(e, az.ErrForbidden) {
		t.Fatal("inactive member read", e)
	}
	if _, e = s.Comment(ctx, participant, "comment", comment); !errors.Is(e, az.ErrForbidden) {
		t.Fatal("inactive replay", e)
	}
	if e = sec.SetMember(ctx, owner, "escalate", az.Member{Tenant: "t", Subject: "owner", Role: "admin", Active: true}); !errors.Is(e, az.ErrForbidden) {
		t.Fatal("member self-promotion", e)
	}
	if e = sec.SetMember(ctx, admin, "cross-tenant", az.Member{Tenant: "other", Subject: "owner", Role: "admin", Active: true}); !errors.Is(e, az.ErrForbidden) {
		t.Fatal("cross tenant member", e)
	}
	if _, e = s.Get(ctx, admin, d.Task.ID, 0); e != nil {
		t.Fatal("admin", e)
	}
}

// Receipts keep only the Ref: a replayed create or comment returns the same
// Ref, and the task read afterwards shows facts written since, not the old ones.
func TestReplayReturnsSameRefAndReceiptStoresNoFacts(t *testing.T) {
	s, _, token, db := fixtureWithStore(t)
	ctx := context.Background()
	in := api.Create{Title: "旧标题", Goal: "goal", Criteria: "criteria"}
	first, e := s.Service.Create(ctx, token, "create", in)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.Service.Edit(ctx, token, "edit", api.Edit{TaskID: first.TaskID, Goal: "goal2", Criteria: "criteria", BasisVersion: 1}); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Service.Rename(ctx, token, "rename", api.Rename{TaskID: first.TaskID, Title: "新标题", SeenTitle: "旧标题"}); e != nil {
		t.Fatal(e)
	}
	replayed, e := s.Service.Create(ctx, token, "create", in)
	if e != nil || replayed != first {
		t.Fatal("replay changed the ref", replayed, first, e)
	}
	if d, e := s.Get(ctx, token, replayed.TaskID, 0); e != nil || d.Task.Title != "新标题" {
		t.Fatal("current facts not visible after replay", d.Task.Title, e)
	}
	comment, e := s.Service.Comment(ctx, token, "comment", api.Comment{TaskID: first.TaskID, Body: "留言"})
	if e != nil || comment.CommitID == "" || comment.TaskID != first.TaskID {
		t.Fatal("comment ref", comment, e)
	}
	for op, key := range map[string]string{"task.create": "create", "task.edit": "edit", "task.rename": "rename", "commit.append": "comment"} {
		stored, e := db.FindReceipt(ctx, record.RequestKey{Tenant: "t", Subject: "u", Operation: op, Key: key})
		if e != nil {
			t.Fatal(op, e)
		}
		var fields map[string]any
		if e = json.Unmarshal(stored.Result, &fields); e != nil {
			t.Fatal(op, e)
		}
		for k := range fields {
			if k != "TaskID" && k != "CommitID" {
				t.Fatal("receipt stores derivable facts", op, k)
			}
		}
	}
}
