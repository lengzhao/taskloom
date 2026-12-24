package scenario_test

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/lengzhao/taskloom/plugins/internal/testproject"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/lengzhao/pluginkit/build"
	"github.com/lengzhao/taskloom/cap/acceptance"
	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/delivery"
	"github.com/lengzhao/taskloom/cap/directory"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/lifecycle"
	"github.com/lengzhao/taskloom/cap/record"
	capsecurity "github.com/lengzhao/taskloom/cap/security"
	"github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/cap/taskview"
	"github.com/lengzhao/taskloom/cap/unitofwork"
	_ "github.com/lengzhao/taskloom/plugins"
	"github.com/lengzhao/taskloom/plugins/security"
	"github.com/lengzhao/taskloom/runtime/config"
)

type fixture struct {
	graph        *build.Result
	ctx          context.Context
	tasks        taskCommands
	ex           executionCommands
	results      resultCommands
	controls     controlCommands
	query        taskview.Queries
	people       directory.Queries
	security     *security.Service
	owner, agent string
	tx           unitofwork.Manager
	exStore      execution.Store
	commits      commit.Log
	deliveries   delivery.Reader
	reviews      acceptance.Reader
}

// setup builds an isolated fixture and lets the test run in parallel with the
// others: each has its own database and instance graph, and what makes them
// slow is password derivation, not shared state. A test needing a second
// fixture builds it with newFixture.
func setup(t *testing.T, override map[string]any) *fixture {
	t.Helper()
	t.Parallel()
	return newFixture(t, override)
}

func newFixture(t testing.TB, override map[string]any) *fixture {
	t.Helper()
	dir := t.TempDir()
	overlay := filepath.Join(dir, "config.yaml")
	if override == nil {
		override = map[string]any{}
	}
	override["sql"] = map[string]any{"config": map[string]any{"dsn": filepath.Join(dir, "db")}}
	b, _ := json.Marshal(override)
	if e := os.WriteFile(overlay, b, 0600); e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	_, graph, e := config.BuildFiles(ctx, "../../base.yaml", overlay)
	if e != nil {
		t.Fatal(e)
	}
	resource, _ := build.GetByID[lifecycle.Resource](graph, "sql")
	if e = resource.Open(ctx); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { resource.Close(ctx) })
	f := &fixture{ctx: ctx, graph: graph}
	commands, _ := build.GetByID[taskcommand.Commands](graph, "task-commands")
	f.people, _ = build.GetByID[directory.Queries](graph, "directory")
	f.query, _ = build.GetByID[taskview.Queries](graph, "task-query")
	f.tasks = taskCommands{commands, f.query}
	ex, _ := build.GetByID[execution.Commands](graph, "execution-commands")
	results, _ := build.GetByID[resultsAPI](graph, "result-commands")
	controls, _ := build.GetByID[flow.Commands](graph, "flow-commands")
	f.ex = executionCommands{ex, readBack{f.query}}
	f.results = resultCommands{results, readBack{f.query}}
	f.controls = controlCommands{controls, readBack{f.query}}
	f.security, _ = build.GetByID[*security.Service](graph, "security")
	f.tx, _ = build.GetByID[unitofwork.Manager](graph, "sql")
	f.exStore, _ = build.GetByID[execution.Store](graph, "sql")
	f.commits, _ = build.GetByID[commit.Log](graph, "sql")
	f.deliveries, _ = build.GetByID[delivery.Reader](graph, "sql")
	f.reviews, _ = build.GetByID[acceptance.Reader](graph, "sql")
	if e := f.security.Bootstrap(ctx, security.AdminInput{Tenant: "t", Subject: "owner", Operator: "test", Reason: "fixture", Password: "AdminPassword123!"}); e != nil {
		t.Fatal(e)
	}
	issued, e := f.security.Login(ctx, capsecurity.LoginInput{Tenant: "t", Username: "owner", Password: "AdminPassword123!"})
	if e != nil {
		t.Fatal(e)
	}
	f.owner = issued.Secret
	if e = f.security.Create(ctx, f.owner, "agent", identity.Principal{Tenant: "t", ID: "agent", Kind: "agent", OwnerID: "owner"}); e != nil {
		t.Fatal(e)
	}
	for _, purpose := range []string{"business"} {
		issued, e = f.security.Issue(ctx, f.owner, purpose, capsecurity.IssueInput{Tenant: "t", Subject: "agent", ExpiresAt: time.Now().Add(time.Hour)})
		if e != nil {
			t.Fatal(e)
		}
		f.agent = issued.Secret
	}
	testproject.Seed(t, graph, "private", "owner")
	testproject.Seed(t, graph, "shared", "owner", "agent")
	return f
}
func (f *fixture) create(t *testing.T) taskview.View {
	t.Helper()
	d, e := f.tasks.Create(f.ctx, f.owner, "create", taskcommand.Create{ProjectID: "private", Title: "task", Goal: "goal", Criteria: "criteria"})
	if e != nil {
		t.Fatal(e)
	}
	return d
}
func (f *fixture) read(t *testing.T, id string) taskview.Snapshot {
	t.Helper()
	v, e := f.query.Read(f.ctx, f.owner, id, taskview.TimelineFilter{})
	if e != nil {
		t.Fatal(e)
	}
	return v.Snapshot
}
func (f *fixture) open(t *testing.T, d taskview.View) taskview.Snapshot {
	t.Helper()
	s := f.read(t, d.Task.ID)
	s, e := f.ex.Assign(f.ctx, f.owner, "assign", execution.Assignment{TaskID: d.Task.ID, Subject: "agent"})
	if e != nil {
		t.Fatal(e)
	}
	s, e = f.ex.Open(f.ctx, f.agent, "open", execution.Open{TaskID: d.Task.ID})
	if e != nil {
		t.Fatal(e)
	}
	return s
}

func TestApprovalCompletesTheTask(t *testing.T) {
	f := setup(t, nil)
	d := f.create(t)
	s := f.open(t, d)
	var e error
	s, e = f.results.Submit(f.ctx, f.agent, "submit", delivery.Submit{TaskID: d.Task.ID, ExecutionID: s.Execution.ID, Body: "immutable result"})
	if e != nil {
		t.Fatal(e)
	}
	if s.Position.State != "accepting" || s.Review == nil {
		t.Fatalf("submission %+v", s)
	}
	submitted := *s.Result
	events, _ := build.GetByID[record.EventLog](f.graph, "sql")
	before, e := events.ReadEvents(f.ctx, "t", 0, 1000)
	if e != nil {
		t.Fatal(e)
	}
	s, e = f.results.Review(f.ctx, f.owner, "approve", acceptance.Decision{TaskID: d.Task.ID, Verdict: acceptance.Verdict{CommitID: submitted.CommitID, Outcome: "approved", Reason: "符合标准"}})
	if e != nil {
		t.Fatal(e)
	}
	after, e := events.ReadEvents(f.ctx, "t", 0, 1000)
	if e != nil || len(after) != len(before)+1 || after[len(after)-1].Kind != record.EventTaskChanged {
		t.Fatal("a command must write exactly one task event", len(before), len(after), e)
	}
	timeline, e := f.commits.List(f.ctx, "t", d.Task.ID, 0, 100)
	if e != nil {
		t.Fatal(e)
	}
	if last := timeline[len(timeline)-1]; last.Kind != acceptance.KindApproved || last.RefID != submitted.CommitID || last.Body != "符合标准" {
		t.Fatal("verdict missing from the timeline", last)
	}
	if s.Position.Status != "completed" || s.NextActor != "" {
		t.Fatalf("approval did not complete %+v", s.Position)
	}
	c, e := f.commits.Get(f.ctx, "t", d.Task.ID, submitted.CommitID)
	if e != nil || c.Body != "immutable result" {
		t.Fatal("result content drift", c, e)
	}
	// Completed is final: rework is a new task, so the completion stands.
	if now := f.read(t, d.Task.ID); now.Position.Status != "completed" || now.Result == nil || now.Result.CommitID != submitted.CommitID {
		t.Fatal("read changed the task", now.Position, now.Result)
	}
}

func TestCancelFencesWritesImmediately(t *testing.T) {
	f := setup(t, nil)
	d := f.create(t)
	s := f.open(t, d)
	old := *s.Execution
	var e error
	s, e = f.controls.Cancel(f.ctx, f.owner, "cancel", flow.Cancel{Reason: "不再需要", TaskID: d.Task.ID})
	if e != nil {
		t.Fatal(e)
	}
	if s.Position.Status != "cancelled" || s.Execution.Writable || s.NextActor != "" {
		t.Fatal("cancel did not fence", s.Execution, s.NextActor)
	}
	if _, e = f.results.Submit(f.ctx, f.agent, "late", delivery.Submit{TaskID: d.Task.ID, ExecutionID: old.ID, Body: "late"}); !errors.Is(e, fault.ErrConflict) {
		t.Fatal("late write", e)
	}
	if items, _ := inbox(f.ctx, f.query, f.agent, nil); len(items) != 0 {
		t.Fatal("cancelled task still waits on the agent", items)
	}
}
func TestConcurrentClaimAndSilenceKeepsExecution(t *testing.T) {
	f := setup(t, nil)
	d := f.create(t)
	s := f.read(t, d.Task.ID)
	var e error
	s, e = f.ex.Assign(f.ctx, f.owner, "assign", execution.Assignment{TaskID: d.Task.ID, Subject: "agent"})
	if e != nil {
		t.Fatal(e)
	}
	in := execution.Open{TaskID: d.Task.ID}
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, key := range []string{"claim-a", "claim-b"} {
		wg.Add(1)
		go func(key string) { defer wg.Done(); _, e := f.ex.Open(f.ctx, f.agent, key, in); errs <- e }(key)
	}
	wg.Wait()
	close(errs)
	ok, conflict := 0, 0
	for e := range errs {
		if e == nil {
			ok++
		} else if errors.Is(e, fault.ErrConflict) {
			conflict++
		} else {
			t.Fatal(e)
		}
	}
	if ok != 1 || conflict != 1 {
		t.Fatal(ok, conflict)
	}
	// Silence never expires an execution: a blind retry still finds it running.
	s = f.read(t, d.Task.ID)
	if !s.Execution.Writable {
		t.Fatal("execution changed without a command")
	}
	if _, e = f.ex.Open(f.ctx, f.agent, "blind-retry", execution.Open{TaskID: d.Task.ID}); !errors.Is(e, fault.ErrConflict) {
		t.Fatal("blind retry", e)
	}
}

// Approval completes a task, so a replacement candidate can only arrive while a
// review is pending; it replaces that review and an old verdict cannot apply.
func TestNewCandidateReplacesPendingReview(t *testing.T) {
	f := setup(t, nil)
	d := f.create(t)
	s := f.open(t, d)
	var e error
	s, e = f.results.Submit(f.ctx, f.agent, "first", delivery.Submit{TaskID: d.Task.ID, ExecutionID: s.Execution.ID, Body: "first"})
	if e != nil {
		t.Fatal(e)
	}
	old := *s.Result
	s, e = f.results.Submit(f.ctx, f.agent, "second", delivery.Submit{TaskID: d.Task.ID, ExecutionID: s.Execution.ID, Body: "second"})
	if e != nil {
		t.Fatal(e)
	}
	if s.Review == nil || s.Review.Outcome != "pending" || s.Review.CommitID == old.CommitID {
		t.Fatal("old review inherited")
	}
	if _, e = f.results.Review(f.ctx, f.owner, "stale-review", acceptance.Decision{TaskID: d.Task.ID, Verdict: acceptance.Verdict{CommitID: old.CommitID, Outcome: "approved"}}); !errors.Is(e, fault.ErrConflict) {
		t.Fatal("old review click", e)
	}
}
func TestFlowWithoutAcceptanceCompletesOnResult(t *testing.T) {
	f := setup(t, map[string]any{"flow": map[string]any{"config": map[string]any{"acceptance": "none"}}})
	d := f.create(t)
	s := f.open(t, d)
	var e error
	s, e = f.results.Submit(f.ctx, f.agent, "submit", delivery.Submit{TaskID: d.Task.ID, ExecutionID: s.Execution.ID, Body: "auto result"})
	if e != nil {
		t.Fatal(e)
	}
	if s.Review != nil || s.Position.Status != "completed" {
		t.Fatal("auto flow did not complete on submission", s.Position)
	}
}

func TestRetryFencesOldExecution(t *testing.T) {
	f := setup(t, nil)
	d := f.create(t)
	s := f.open(t, d)
	old := *s.Execution
	// A restarted agent gets a new credential, which replaces the old one: the
	// old instance can no longer authenticate, let alone write.
	other, e := f.security.Issue(f.ctx, f.owner, "other-instance", capsecurity.IssueInput{Tenant: "t", Subject: "agent", ExpiresAt: time.Now().Add(time.Hour)})
	if e != nil {
		t.Fatal(e)
	}
	s = f.read(t, d.Task.ID)
	s, e = f.ex.Open(f.ctx, other.Secret, "retry", execution.Open{TaskID: d.Task.ID})
	if e != nil {
		t.Fatal(e)
	}
	if s.Execution.ID == old.ID {
		t.Fatal("retry switched round or reused generation")
	}
	var coded *fault.Error
	// The same Agent's new credential still cannot deliver the superseded execution.
	if _, e = f.results.Submit(f.ctx, other.Secret, "old-exec-new-cred", delivery.Submit{TaskID: d.Task.ID, ExecutionID: old.ID, Body: "late old"}); !errors.As(e, &coded) || coded.Code != fault.CodeNotYourExecution {
		t.Fatal("new credential delivered the old execution", e)
	}
	if _, e = f.results.Submit(f.ctx, f.agent, "old-result", delivery.Submit{TaskID: d.Task.ID, ExecutionID: old.ID, Body: "late old"}); !errors.Is(e, identity.ErrUnauthenticated) {
		t.Fatal("old execution wrote", e)
	}
}

// The receipt keeps only the command's Ref: a replay returns that Ref, while
// facts are read at the time of the replay, never the stale state of the write.
func TestReplayReturnsSameRefAndCurrentFacts(t *testing.T) {
	f := setup(t, nil)
	d := f.create(t)
	s := f.open(t, d)
	results, _ := build.GetByID[resultsAPI](f.graph, "result-commands")
	in := delivery.Submit{TaskID: d.Task.ID, ExecutionID: s.Execution.ID, Body: "result"}
	first, e := results.Submit(f.ctx, f.agent, "submit", in)
	if e != nil {
		t.Fatal(e)
	}
	if first.TaskID != d.Task.ID {
		t.Fatal("ref does not name the task and round", first)
	}
	submitted := f.read(t, d.Task.ID).Result
	if first.ResultID != submitted.CommitID {
		t.Fatal("ref does not name submitted result", first, submitted)
	}
	if _, e = f.results.Review(f.ctx, f.owner, "approve", acceptance.Decision{TaskID: d.Task.ID, Verdict: acceptance.Verdict{CommitID: submitted.CommitID, Outcome: "approved"}}); e != nil {
		t.Fatal(e)
	}
	replayed, e := results.Submit(f.ctx, f.agent, "submit", in)
	if e != nil || replayed != first {
		t.Fatal("replay changed the ref", replayed, first, e)
	}
	if now := f.read(t, d.Task.ID); now.Position.Status != flow.PhaseCompleted {
		t.Fatal("current facts not visible after replay", now.Position)
	}
	receipts, _ := build.GetByID[record.Receipts](f.graph, "sql")
	stored, e := receipts.FindReceipt(f.ctx, record.RequestKey{Tenant: "t", Subject: "agent", Operation: "result.submit", Key: "submit"})
	if e != nil {
		t.Fatal(e)
	}
	var fields map[string]any
	if e = json.Unmarshal(stored.Result, &fields); e != nil {
		t.Fatal(e)
	}
	for k := range fields {
		if k != "TaskID" && k != "ExecutionID" && k != "ResultID" {
			t.Fatal("receipt stores derivable facts", k)
		}
	}
}

// resultsAPI is what the result-commands node provides.
type resultsAPI interface {
	delivery.Commands
	acceptance.Commands
}
