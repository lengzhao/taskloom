package scenario_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	capsecurity "github.com/lengzhao/taskloom/cap/security"

	"github.com/lengzhao/pluginkit/build"
	"github.com/lengzhao/taskloom/cap/acceptance"
	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/delivery"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/cap/taskview"
)

func (f *fixture) human(t *testing.T, id string) string {
	t.Helper()
	if e := f.security.CreateUser(f.ctx, f.owner, "create-"+id, capsecurity.UserInput{Tenant: "t", Username: id, Password: "UserPassword123!"}); e != nil {
		t.Fatal(e)
	}
	v, e := f.security.Login(f.ctx, capsecurity.LoginInput{Tenant: "t", Username: id, Password: "UserPassword123!"})
	if e != nil {
		t.Fatal(e)
	}
	return v.Secret
}

func TestHumanProcessesAndSubmitsWithoutRuntimeProof(t *testing.T) {
	f := setup(t, nil)
	worker := f.human(t, "worker")
	d := f.create(t)
	s := f.read(t, d.Task.ID)
	var e error
	s, e = f.ex.Assign(f.ctx, f.owner, "assign-human", execution.Assignment{TaskID: d.Task.ID, Subject: "worker"})
	if e != nil {
		t.Fatal(e)
	}
	// Assigning a person starts their manual work; there is no separate claim.
	s, e = f.snap(worker, d.Task.ID)
	if e != nil || s.CanOpen || !s.CanSubmit || !s.CanAssign || s.CanManage {
		t.Fatalf("human flags %+v %v", s, e)
	}
	items, e := inbox(f.ctx, f.query, worker, nil)
	if e != nil || len(items) != 1 || items[0].NextActor != taskview.ActorAssignee {
		t.Fatal(items, e)
	}
	if _, e = f.people.People(f.ctx, worker, az.MemberQuery{}); e != nil {
		t.Fatal("human delegate cannot list people", e)
	}
	if !s.Execution.Writable || s.Execution.CredentialID != "" || s.Execution.Subject != "worker" {
		t.Fatal("human requires no runtime", s.Execution)
	}
	if _, e = f.ex.Open(f.ctx, worker, "duplicate-start", execution.Open{TaskID: d.Task.ID}); !errors.Is(e, fault.ErrConflict) {
		t.Fatal("duplicate human execution", e)
	}
	v := *s.Execution
	s, e = f.results.Submit(f.ctx, worker, "human-result", delivery.Submit{TaskID: d.Task.ID, ExecutionID: v.ID, Body: "人工完成的结果"})
	if e != nil {
		t.Fatal(e)
	}
	if s.Review == nil || s.Review.Reviewer != "owner" {
		t.Fatal("human submission", s)
	}
	s, e = f.results.Review(f.ctx, f.owner, "approve", acceptance.Decision{TaskID: d.Task.ID, Verdict: acceptance.Verdict{CommitID: s.Result.CommitID, Outcome: "approved"}})
	if e != nil || s.Position.Status != "completed" {
		t.Fatal("human completion must not wait on runtime proof", s, e)
	}
}

func TestHumanCanDelegateButOldWorkCannotSubmit(t *testing.T) {
	f := setup(t, nil)
	worker := f.human(t, "worker")
	other := f.human(t, "other")
	d := f.create(t)
	s := f.read(t, d.Task.ID)
	s, e := f.ex.Assign(f.ctx, f.owner, "assign-human", execution.Assignment{TaskID: d.Task.ID, Subject: "worker"})
	if e != nil {
		t.Fatal(e)
	}
	if e = f.tasks.SetParticipant(f.ctx, f.owner, "other-participant", taskcommand.Participation{TaskID: d.Task.ID, Subject: "other", Present: true}); e != nil {
		t.Fatal(e)
	}
	if _, e = f.ex.Assign(f.ctx, other, "unauthorized-delegate", execution.Assignment{TaskID: d.Task.ID, Subject: "agent"}); !errors.Is(e, az.ErrForbidden) {
		t.Fatal("participant can delegate", e)
	}
	old := *s.Execution
	if old.CredentialID != "" || old.Subject != "worker" || !old.Writable {
		t.Fatal("assignment did not start manual work", old)
	}
	s, e = f.ex.Assign(f.ctx, worker, "delegate", execution.Assignment{TaskID: d.Task.ID, Subject: "agent"})
	if e != nil {
		t.Fatal(e)
	}
	if s.Assignee != "agent" || s.Execution.Writable {
		t.Fatal("delegation not fenced", s)
	}
	if _, e = f.results.Submit(f.ctx, worker, "stale-human-result", delivery.Submit{TaskID: d.Task.ID, ExecutionID: old.ID, Body: "too late"}); !errors.Is(e, fault.ErrConflict) {
		t.Fatal("old human submission accepted", e)
	}
	// The old handler made this assignment, so it may change it again; that
	// starts new work and never revives the fenced execution.
	if _, e = f.ex.Assign(f.ctx, other, "not-the-assigner", execution.Assignment{TaskID: d.Task.ID, Subject: "other"}); !errors.Is(e, az.ErrForbidden) {
		t.Fatal("participant who neither handles nor assigned can reassign", e)
	}
	if s, e = f.ex.Assign(f.ctx, worker, "assigner-reassigns", execution.Assignment{TaskID: d.Task.ID, Subject: "agent"}); e != nil || s.Assignee != "agent" {
		t.Fatal("assigner cannot reassign", e)
	}
	if _, e = f.results.Submit(f.ctx, worker, "stale-human-result-2", delivery.Submit{TaskID: d.Task.ID, ExecutionID: old.ID, Body: "still too late"}); !errors.Is(e, fault.ErrConflict) {
		t.Fatal("reassignment revived old execution", e)
	}
	s, e = f.ex.Open(f.ctx, f.agent, "agent-start", execution.Open{TaskID: d.Task.ID})
	if e != nil {
		t.Fatal(e)
	}
	if s.Execution.CredentialID == "" || s.Execution.ID == old.ID {
		t.Fatal("agent claim", s)
	}
	// Reassigning a running agent fences it at once; nothing waits for it to stop.
	version := int64(0)
	edit := taskcommand.WaitEdit{TaskID: d.Task.ID, ExpectedVersion: &version, Tasks: []string{f.named(t, "dependency").Task.ID}}
	if err := f.tasks.Wait(f.ctx, f.agent, "pause", edit); err != nil {
		t.Fatal(err)
	}
	version++
	view, err := f.query.Read(f.ctx, worker, d.Task.ID, taskview.TimelineFilter{})
	if err != nil || view.CanWait || !view.CanClearWait {
		t.Fatal("assigner should only be able to clear", err)
	}
	if err := f.tasks.Wait(f.ctx, worker, "replace", edit); !errors.Is(err, az.ErrForbidden) {
		t.Fatal(err)
	}
	edit.Clear, edit.Tasks = true, nil
	if err := f.tasks.Wait(f.ctx, other, "deny-clear", edit); !errors.Is(err, az.ErrForbidden) {
		t.Fatal(err)
	}
	if err := f.tasks.Wait(f.ctx, worker, "resume", edit); err != nil {
		t.Fatal(err)
	}
	agentRun := *s.Execution
	if s, e = f.ex.Assign(f.ctx, f.owner, "reassign", execution.Assignment{TaskID: d.Task.ID, Subject: "worker"}); e != nil || s.Execution.ID == agentRun.ID || s.Execution.CredentialID != "" {
		t.Fatal("reassign over a running agent", e)
	}
	if _, e = f.results.Submit(f.ctx, f.agent, "stale-agent-result", delivery.Submit{TaskID: d.Task.ID, ExecutionID: agentRun.ID, Body: "too late"}); e == nil {
		t.Fatal("fenced agent submitted")
	}
	d2, e := f.query.Read(f.ctx, f.owner, d.Task.ID, taskview.TimelineFilter{})
	if e != nil || d2.Task.Owner != "owner" {
		t.Fatal("delegation changed owner", e)
	}
}

func TestHumanDelegationRevokedWithParticipation(t *testing.T) {
	f := setup(t, nil)
	worker := f.human(t, "worker")
	d := f.create(t)
	_, e := f.ex.Assign(f.ctx, f.owner, "assign", execution.Assignment{TaskID: d.Task.ID, Subject: "worker"})
	if e != nil {
		t.Fatal(e)
	}
	if e = f.tasks.SetParticipant(f.ctx, f.owner, "remove", taskcommand.Participation{TaskID: d.Task.ID, Subject: "worker", Present: false}); e != nil {
		t.Fatal(e)
	}
	if _, e = f.ex.Assign(f.ctx, worker, "delegate", execution.Assignment{TaskID: d.Task.ID, Subject: "agent"}); !errors.Is(e, az.ErrForbidden) {
		t.Fatal("removed handler can delegate", e)
	}
	// A disabled target is not eligible even if the caller is the administrator.
	members, _ := build.GetByID[az.MemberStore](f.graph, "sql")
	if e = f.tx.Do(f.ctx, func(ctx context.Context) error {
		return members.SetMember(ctx, az.Member{Tenant: "t", Subject: "worker", Role: "member", Active: false})
	}); e != nil {
		t.Fatal(e)
	}
	if _, e = f.ex.Assign(f.ctx, f.owner, "inactive", execution.Assignment{TaskID: d.Task.ID, Subject: "worker"}); !errors.Is(e, az.ErrForbidden) {
		t.Fatal("inactive human assigned", e)
	}
}

// The task list shows, for each readable task, who handles it, its parent and
// when its timeline last changed; a task the caller cannot read is left out.
// Assigning the owner records no participation: the owner already holds every right.
func TestOverviewAndOwnerSelfAssignment(t *testing.T) {
	f := setup(t, nil)
	outsider := f.human(t, "outsider")
	parent := f.create(t)
	child, e := f.tasks.Create(f.ctx, f.owner, "child", taskcommand.Create{Title: "child", Goal: "g", Criteria: "c", ParentID: parent.Task.ID})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.ex.Assign(f.ctx, f.owner, "self", execution.Assignment{TaskID: child.Task.ID, Subject: "owner"}); e != nil {
		t.Fatal(e)
	}
	if s := f.read(t, child.Task.ID); s.Assignee != "owner" || len(s.Participants) != 0 {
		t.Fatal("owner self-assignment", s.Assignee, s.Participants)
	}
	list := func(token string, ids []string) ([]taskview.Summary, error) {
		rows, _, e := f.query.List(f.ctx, token, taskview.ListFilter{IDs: ids})
		return rows, e
	}
	items, e := list(f.owner, nil)
	if e != nil {
		t.Fatal(e)
	}
	byID := map[string]taskview.Summary{}
	for _, x := range items {
		byID[x.Task.ID] = x
	}
	if c := byID[child.Task.ID]; c.Assignee != "owner" || c.ParentID != parent.Task.ID || c.UpdatedAt.IsZero() || c.Position.Status != "active" {
		t.Fatal("child row", c)
	}
	if p := byID[parent.Task.ID]; p.Assignee != "" || p.ParentID != "" || p.UpdatedAt.IsZero() {
		t.Fatal("parent row", p)
	}
	if mine, e := list(outsider, nil); e != nil || len(mine) != 0 {
		t.Fatal("list leaked unreadable tasks", mine, e)
	}

	// Naming tasks limits every list to them; a missing or unreadable task is
	// left out exactly as in the full list.
	ids := []string{child.Task.ID, "missing", child.Task.ID}
	if items, e := list(f.owner, ids); e != nil || len(items) != 1 || !reflect.DeepEqual(items[0], byID[child.Task.ID]) {
		t.Fatal("list by id", items, e)
	}
	if items, e := list(outsider, ids); e != nil || len(items) != 0 {
		t.Fatal("list by id leaked", items, e)
	}
	full, e := inbox(f.ctx, f.query, f.owner, nil)
	if e != nil {
		t.Fatal(e)
	}
	for _, x := range full {
		if items, e := inbox(f.ctx, f.query, f.owner, []string{x.TaskID, "missing"}); e != nil || len(items) != 1 || items[0] != x {
			t.Fatal("inbox by id", x, items, e)
		}
	}
	if len(full) == 0 {
		t.Fatal("inbox empty")
	}
	many := make([]string, 101)
	for i := range many {
		many[i] = fmt.Sprint("t", i)
	}
	for _, e := range []error{
		func() error { _, e := list(f.owner, many); return e }(),
		func() error { _, e := inbox(f.ctx, f.query, f.owner, many); return e }(),
		func() error { _, e := list(f.owner, []string{""}); return e }(),
	} {
		if !errors.Is(e, fault.ErrInput) {
			t.Fatal("bad id list accepted", e)
		}
	}
}

func TestHandlerDelegatesToOwnAgentForAnotherOwner(t *testing.T) {
	f := setup(t, nil)
	worker := f.human(t, "worker")
	agent, err := f.security.CreateOwnAgent(f.ctx, worker, "new", "worker", "helper")
	if err != nil {
		t.Fatal(err)
	}
	issued, err := f.security.IssueOwnAgent(f.ctx, worker, "issue", agent, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	d := f.create(t)
	id := d.Task.ID
	if _, err = f.ex.Assign(f.ctx, f.owner, "assign", execution.Assignment{TaskID: id, Subject: "worker"}); err != nil {
		t.Fatal(err)
	}
	v, err := f.query.Read(f.ctx, worker, id, taskview.TimelineFilter{})
	if err != nil || !v.CanAssign || v.Assignee != v.Viewer || !v.ForMe {
		t.Fatal("missing handover action", err)
	}
	in := execution.Assignment{TaskID: id, Subject: agent, Delegate: true, Message: "先查原因"}
	if _, err = f.ex.Assign(f.ctx, f.owner, "stale", in); err == nil {
		t.Fatal("owner bypassed current handler")
	}
	bad := in
	bad.Subject = "owner"
	if _, err = f.ex.Assign(f.ctx, worker, "not-agent", bad); err == nil {
		t.Fatal("delegated to human")
	}
	bad.Delegate, bad.Subject = false, "missing"
	if _, err = f.ex.Assign(f.ctx, worker, "missing", bad); err == nil {
		t.Fatal("assigned missing target")
	}
	for i := 0; i < 2; i++ {
		if _, err = f.ex.Assign(f.ctx, worker, "delegate", in); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = f.ex.Assign(f.ctx, worker, "again", in); err == nil {
		t.Fatal("stale handover")
	}
	got, err := f.query.Read(f.ctx, issued.Secret, id, taskview.TimelineFilter{})
	if err != nil || len(got.Commits) != len(v.Commits)+1 {
		t.Fatal("expected one message", got.Commits, err)
	}
	last := got.Commits[len(got.Commits)-1]
	if last.Kind != "comment" || last.Author != "worker" || last.Body != in.Message {
		t.Fatal(last)
	}
	rows, _, err := f.query.List(f.ctx, issued.Secret, taskview.ListFilter{Mine: true})
	if err != nil || len(rows) != 1 || rows[0].Task.ID != id || rows[0].DelegatedBy != "worker" || !rows[0].NeedsClaim || !rows[0].ForMe {
		t.Fatal("agent inbox", rows, err)
	}
	humanRows, _, err := f.query.List(f.ctx, worker, taskview.ListFilter{IDs: []string{id}})
	if err != nil || len(humanRows) != 1 || humanRows[0].DelegatedBy != "" {
		t.Fatal("delegation disclosed to human", humanRows, err)
	}
	// Even assigning the same Agent again replaces the assigning actor.
	if _, err = f.ex.Assign(f.ctx, f.owner, "owner-reassign", execution.Assignment{TaskID: id, Subject: agent}); err != nil {
		t.Fatal(err)
	}
	rows, _, err = f.query.List(f.ctx, issued.Secret, taskview.ListFilter{IDs: []string{id}})
	if err != nil || len(rows) != 1 || rows[0].DelegatedBy != "" {
		t.Fatal("stale delegation", rows, err)
	}
	if _, err = f.ex.Assign(f.ctx, worker, "delegate-again", execution.Assignment{TaskID: id, Subject: agent}); err != nil {
		t.Fatal(err)
	}
	run, err := f.ex.Open(f.ctx, issued.Secret, "claim", execution.Open{TaskID: id})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.results.Submit(f.ctx, issued.Secret, "submit", delivery.Submit{TaskID: id, ExecutionID: run.Execution.ID, Body: "done"}); err != nil {
		t.Fatal(err)
	}
	after, err := f.query.Read(f.ctx, f.owner, id, taskview.TimelineFilter{})
	if err != nil || after.Task.Owner != d.Task.Owner || after.Position.Acceptance != d.Position.Acceptance || !after.CanReview || after.Assignee != agent {
		t.Fatal("original owner must review agent result", err)
	}
}

func TestPublicAgentHandover(t *testing.T) {
	f := setup(t, nil)
	worker := f.human(t, "worker")
	if err := f.security.Create(f.ctx, f.owner, "create-public", identity.Principal{Tenant: "t", ID: "shared", Kind: "agent"}); err != nil {
		t.Fatal(err)
	}
	issued, err := f.security.IssueOwnAgent(f.ctx, f.owner, "issue-public", "shared", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	id := f.create(t).Task.ID
	if _, err = f.ex.Assign(f.ctx, f.owner, "assign", execution.Assignment{TaskID: id, Subject: "worker"}); err != nil {
		t.Fatal(err)
	}
	if _, err = f.ex.Assign(f.ctx, worker, "delegate", execution.Assignment{TaskID: id, Subject: "shared", Delegate: true}); err != nil {
		t.Fatal(err)
	}
	rows, _, err := f.query.List(f.ctx, issued.Secret, taskview.ListFilter{Mine: true})
	if err != nil || len(rows) != 1 || rows[0].Task.ID != id || !rows[0].NeedsClaim || !rows[0].ForMe || rows[0].DelegatedBy != "" {
		t.Fatal(rows, err)
	}
	if _, err = f.ex.Open(f.ctx, issued.Secret, "open", execution.Open{TaskID: id}); err != nil {
		t.Fatal(err)
	}
}

func TestHandlerDelegatesToAnotherMembersAgent(t *testing.T) {
	f := setup(t, nil)
	worker := f.human(t, "worker")
	peer := f.human(t, "peer")
	agent, err := f.security.CreateOwnAgent(f.ctx, peer, "new-peer-agent", "peer", "helper")
	if err != nil {
		t.Fatal(err)
	}
	issued, err := f.security.IssueOwnAgent(f.ctx, peer, "issue-peer", agent, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	id := f.create(t).Task.ID
	if _, err = f.ex.Assign(f.ctx, f.owner, "assign", execution.Assignment{TaskID: id, Subject: "worker"}); err != nil {
		t.Fatal(err)
	}
	if _, err = f.ex.Assign(f.ctx, worker, "delegate", execution.Assignment{TaskID: id, Subject: agent, Delegate: true, Message: "请协助"}); err != nil {
		t.Fatal(err)
	}
	v, err := f.query.Read(f.ctx, issued.Secret, id, taskview.TimelineFilter{})
	if err != nil || v.Assignee != agent || v.ForMe {
		t.Fatal("expected assignment without trusted wake", err, v.Assignee, v.ForMe)
	}
}
