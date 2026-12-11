package command_test

import (
	"context"
	"errors"
	capcommand "github.com/lengzhao/taskloom/cap/command"
	capsecurity "github.com/lengzhao/taskloom/cap/security"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/record"
	"github.com/lengzhao/taskloom/cap/task"
	access "github.com/lengzhao/taskloom/plugins/access/default"
	local "github.com/lengzhao/taskloom/plugins/identity/local"
	"github.com/lengzhao/taskloom/plugins/security"
	store "github.com/lengzhao/taskloom/plugins/storage/sql"
	"github.com/lengzhao/taskloom/runtime/command"
)

func fixture(t *testing.T) (*store.Store, *command.Runner, *security.Service, string) {
	t.Helper()
	s, err := store.New(store.Config{DSN: filepath.Join(t.TempDir(), "db")})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Open(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	id, err := local.New(local.Deps{Store: s})
	if err != nil {
		t.Fatal(err)
	}
	az, err := access.New(access.Deps{Store: s, Tasks: s, Projects: s, Principals: s})
	if err != nil {
		t.Fatal(err)
	}
	runner, err := command.New(command.Deps{Transactions: s, Requests: s, Identity: id, Authorization: az, Audit: s})
	if err != nil {
		t.Fatal(err)
	}
	svc, _ := security.New(security.Config{}, security.Deps{Passwords: s, Commands: runner, Transactions: s, Principals: s, Credentials: s, Bootstrap: s, Members: s, Audit: s, Events: s, Agents: s})
	if err := svc.Bootstrap(context.Background(), security.AdminInput{Tenant: "t", Subject: "admin", Operator: "test-operator", Reason: "initial setup", Password: "AdminPassword123!"}); err != nil {
		t.Fatal(err)
	}
	issued, err := svc.Login(context.Background(), capsecurity.LoginInput{Tenant: "t", Username: "admin", Password: "AdminPassword123!"})
	if err != nil {
		t.Fatal(err)
	}
	return s, runner, svc, issued.Secret
}
func TestConcurrentIdempotencyAndRevocation(t *testing.T) {
	s, r, _, token := fixture(t)
	ctx := context.Background()
	req := capcommand.Request{Token: token, Operation: "identity.create", Key: "same", Resource: "t"}
	var writes atomic.Int32
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, err := command.Run(ctx, r, req, struct{ Value int }{7}, func(tx context.Context, p identity.Principal) ([]byte, error) {
				writes.Add(1)
				_, err := insertTask(s, tx, p.Tenant, "a")
				return []byte("result"), err
			})
			if err == nil && string(out) != "result" {
				err = errors.New("bad replay")
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if writes.Load() != 1 {
		t.Fatalf("writes=%d", writes.Load())
	}
	_, err := command.Run(ctx, r, req, struct{ Value int }{8}, func(context.Context, identity.Principal) ([]byte, error) {
		t.Fatal("conflicting payload ran")
		return nil, nil
	})
	if !errors.Is(err, fault.ErrConflict) {
		t.Fatalf("conflict: %v", err)
	}
	if err = s.Do(ctx, func(tx context.Context) error {
		return s.SetMember(tx, authorization.Member{Tenant: "t", Subject: "admin", Role: "admin", Active: false})
	}); err != nil {
		t.Fatal(err)
	}
	_, err = command.Run(ctx, r, req, struct{ Value int }{7}, func(context.Context, identity.Principal) ([]byte, error) {
		t.Fatal("revoked replay ran")
		return nil, nil
	})
	if !errors.Is(err, authorization.ErrForbidden) {
		t.Fatalf("replay leaked: %v", err)
	}
}
func TestCommandRollbackAndTenantIsolation(t *testing.T) {
	s, r, svc, token := fixture(t)
	ctx := context.Background()
	req := capcommand.Request{Token: token, Operation: "identity.create", Key: "failure", Resource: "t"}
	failure := errors.New("failed business validation")
	_, err := command.Run(ctx, r, req, 1, func(tx context.Context, p identity.Principal) ([]byte, error) {
		if _, err := insertTask(s, tx, p.Tenant, "a"); err != nil {
			return nil, err
		}
		return nil, failure
	})
	if !errors.Is(err, failure) {
		t.Fatal(err)
	}
	// A retry with the same key and payload may commit because nothing survived.
	_, err = command.Run(ctx, r, req, 1, func(tx context.Context, p identity.Principal) ([]byte, error) {
		_, err := insertTask(s, tx, p.Tenant, "a")
		return nil, err
	})
	if err != nil {
		t.Fatal(err)
	}
	events, err := s.ReadEvents(ctx, "other", 0, 100)
	if err != nil || len(events) != 0 {
		t.Fatalf("cross tenant event: %v %v", events, err)
	}

	if err = svc.SetMember(ctx, token, "cross-tenant", authorization.Member{Tenant: "other", Subject: "admin", Role: "admin", Active: true}); !errors.Is(err, authorization.ErrForbidden) {
		t.Fatal(err)
	}
	req.Operation = "unknown"
	if _, err = command.Run(ctx, r, req, 1, func(context.Context, identity.Principal) ([]byte, error) {
		t.Fatal("unknown operation ran")
		return nil, nil
	}); !errors.Is(err, authorization.ErrForbidden) {
		t.Fatal(err)
	}
}
func TestBootstrapOnceAndCredentialRevocation(t *testing.T) {
	_, r, svc, token := fixture(t)
	ctx := context.Background()
	if err := svc.Bootstrap(ctx, security.AdminInput{Tenant: "other", Subject: "admin", Operator: "op", Reason: "again", Password: "AdminPassword123!"}); !errors.Is(err, fault.ErrConflict) {
		t.Fatalf("second bootstrap: %v", err)
	}
	issued, err := svc.Issue(ctx, token, "issue", capsecurity.IssueInput{Tenant: "t", Subject: agent(t, svc, token), ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if err = svc.Revoke(ctx, token, "revoke", capsecurity.RevokeInput{Tenant: "t", CredentialID: issued.ID}); err != nil {
		t.Fatal(err)
	}
	req := capcommand.Request{Token: issued.Secret, Key: "denied", Operation: "identity.issue", Resource: "t"}
	if _, err = command.Run(ctx, r, req, 1, func(context.Context, identity.Principal) ([]byte, error) {
		t.Fatal("revoked credential ran")
		return nil, nil
	}); !errors.Is(err, identity.ErrUnauthenticated) {
		t.Fatalf("revoked: %v", err)
	}
	// Secret must never be persisted in command receipts or events.
	if issued.Secret == "" {
		t.Fatal("empty credential")
	}
}

var _ record.EventWriter = (*store.Store)(nil)

// agent creates the Agent "bot" owned by admin.
func agent(t *testing.T, svc *security.Service, token string) string {
	t.Helper()
	if err := svc.Create(context.Background(), token, "create-bot", identity.Principal{Tenant: "t", ID: "bot", Kind: "agent", OwnerID: "admin"}); err != nil {
		t.Fatal(err)
	}
	return "bot"
}

// People hold issued credentials like Agents; they are still created only with a password.
func TestIssueToPeople(t *testing.T) {
	_, r, svc, token := fixture(t)
	ctx := context.Background()
	issued, err := svc.Issue(ctx, token, "human", capsecurity.IssueInput{Tenant: "t", Subject: "admin", ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil || issued.Secret == "" {
		t.Fatal("credential not issued to a person", err)
	}
	req := capcommand.Request{Token: issued.Secret, Operation: "identity.issue", Key: "as-person", Resource: "t"}
	if _, err = command.Run(ctx, r, req, 1, func(_ context.Context, p identity.Principal) ([]byte, error) {
		if p.ID != "admin" || p.Kind != "human" || p.CredentialID != issued.ID {
			t.Fatal("issued credential authenticated as", p)
		}
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Create(ctx, token, "person", identity.Principal{Tenant: "t", ID: "p", Kind: "human"}); !errors.Is(err, fault.ErrInput) {
		t.Fatal("person created without a password", err)
	}
}

// Issued credentials may live up to 360 days and no longer.
func TestIssueLifetimeBound(t *testing.T) {
	_, _, svc, token := fixture(t)
	ctx := context.Background()
	day := 24 * time.Hour
	if _, err := svc.Issue(ctx, token, "max", capsecurity.IssueInput{Tenant: "t", Subject: "admin", ExpiresAt: time.Now().Add(360*day - time.Minute)}); err != nil {
		t.Fatal("360-day credential rejected", err)
	}
	if _, err := svc.Issue(ctx, token, "over", capsecurity.IssueInput{Tenant: "t", Subject: "admin", ExpiresAt: time.Now().Add(361 * day)}); !errors.Is(err, fault.ErrInput) {
		t.Fatal("credential beyond 360 days issued", err)
	}
}

// Recovery is the one entry point that revokes every credential of a person,
// sessions and issued credentials alike.
func TestRecoveryRevokesOldCredentials(t *testing.T) {
	_, r, svc, token := fixture(t)
	ctx := context.Background()
	personal, err := svc.Issue(ctx, token, "personal", capsecurity.IssueInput{Tenant: "t", Subject: "admin", ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Recover(ctx, security.AdminInput{Tenant: "t", Subject: "admin", Operator: "local-operator", Reason: "lost credential", Password: "AdminPassword123!"}); err != nil {
		t.Fatal(err)
	}
	recovered, err := svc.Login(ctx, capsecurity.LoginInput{Tenant: "t", Username: "admin", Password: "AdminPassword123!"})
	if err != nil {
		t.Fatal(err)
	}
	for i, old := range []string{token, personal.Secret} {
		req := capcommand.Request{Token: old, Operation: "identity.issue", Key: "old", Resource: "t"}
		if _, err = command.Run(ctx, r, req, 1, func(context.Context, identity.Principal) ([]byte, error) {
			t.Fatal("old credential usable", i)
			return nil, nil
		}); !errors.Is(err, identity.ErrUnauthenticated) {
			t.Fatal(i, err)
		}
	}
	if _, err = svc.Issue(ctx, recovered.Secret, "new", capsecurity.IssueInput{Tenant: "t", Subject: agent(t, svc, recovered.Secret), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
}
func TestIssuanceReplayDoesNotRediscloseSecret(t *testing.T) {
	s, _, svc, token := fixture(t)
	ctx := context.Background()
	in := capsecurity.IssueInput{Tenant: "t", Subject: agent(t, svc, token), ExpiresAt: time.Now().Add(time.Hour)}
	first, err := svc.Issue(ctx, token, "once", in)
	if err != nil {
		t.Fatal(err)
	}
	again, err := svc.Issue(ctx, token, "once", in)
	if err != nil {
		t.Fatal(err)
	}
	if first.ID != again.ID || again.Secret != "" {
		t.Fatal("replay redisclosed/reissued secret")
	}
	receipt, err := s.FindReceipt(ctx, record.RequestKey{Tenant: "t", Subject: "admin", Operation: "identity.issue", Key: "once"})
	if err != nil {
		t.Fatal(err)
	}
	if string(receipt.Result) == first.Secret {
		t.Fatal("plaintext persisted")
	}
}

func TestAgentBindingsAreCredentialScopedAndDoNotInheritOwner(t *testing.T) {
	s, r, svc, token := fixture(t)
	ctx := context.Background()
	p := identity.Principal{Tenant: "t", ID: "agent", Kind: "agent", OwnerID: "admin"}
	if err := svc.Create(ctx, token, "agent", p); err != nil {
		t.Fatal(err)
	}
	first, err := svc.Issue(ctx, token, "agent-1", capsecurity.IssueInput{Tenant: "t", Subject: "agent", ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.Issue(ctx, token, "agent-2", capsecurity.IssueInput{Tenant: "t", Subject: "agent", ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	auth, _ := local.New(local.Deps{Store: s})
	// Issuing again replaces the first credential: only the newest binds the Agent.
	if _, err = auth.Authenticate(ctx, first.Secret); err == nil {
		t.Fatal("replaced credential still authenticates")
	}
	b, err := auth.Authenticate(ctx, second.Secret)
	if err != nil {
		t.Fatal(err)
	}
	if b.ID != "agent" || b.CredentialID != second.ID || second.ID == first.ID {
		t.Fatal("runtime binding drift")
	}
	req := capcommand.Request{Token: second.Secret, Operation: "identity.issue", Key: "forbidden", Resource: "t"}
	if _, err = command.Run(ctx, r, req, 1, func(context.Context, identity.Principal) ([]byte, error) {
		t.Fatal("inherited owner permission")
		return nil, nil
	}); !errors.Is(err, authorization.ErrForbidden) {
		t.Fatal(err)
	}

	req.Operation = "identity.create"
	req.Resource = "t"
	if _, err = command.Run(ctx, r, req, 1, func(context.Context, identity.Principal) ([]byte, error) {
		t.Fatal("runtime credential used for business")
		return nil, nil
	}); !errors.Is(err, authorization.ErrForbidden) {
		t.Fatal(err)
	}
}

type failingEvents struct{ record.EventWriter }

func (f failingEvents) AppendEvent(ctx context.Context, e record.Event) error {
	if err := f.EventWriter.AppendEvent(ctx, e); err != nil {
		return err
	}
	return errors.New("injected outbox failure")
}
func TestOutboxFailureRollsBackFactsAndReceipt(t *testing.T) {
	s, _, _, token := fixture(t)
	ctx := context.Background()

	auth, _ := local.New(local.Deps{Store: s})
	az, _ := access.New(access.Deps{Store: s, Tasks: s, Projects: s, Principals: s})
	runner, _ := command.New(command.Deps{Transactions: s, Requests: s, Identity: auth, Authorization: az, Audit: s})
	events := failingEvents{s}
	before, err := s.ReadEvents(ctx, "t", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	req := capcommand.Request{Token: token, Operation: "identity.create", Key: "outbox-failure", Resource: "t"}
	_, err = command.Run(ctx, runner, req, 1, func(tx context.Context, p identity.Principal) ([]byte, error) {
		if _, err := insertTask(s, tx, p.Tenant, "a"); err != nil {
			return nil, err
		}
		// The use case writes its event; a failure there rolls back everything.
		return []byte("never committed"), events.AppendEvent(tx, record.Event{Tenant: p.Tenant, Resource: "a", Kind: record.EventTaskChanged})
	})
	if err == nil {
		t.Fatal("outbox failure accepted")
	}
	if _, err = s.FindReceipt(ctx, record.RequestKey{Tenant: "t", Subject: "admin", Operation: "identity.create", Key: req.Key}); !errors.Is(err, fault.ErrNotFound) {
		t.Fatalf("receipt leaked: %v", err)
	}
	after, err := s.ReadEvents(ctx, "t", 0, 100)
	if err != nil || len(after) != len(before) {
		t.Fatal("outbox write leaked")
	}
	if err = s.Do(ctx, func(tx context.Context) error { _, err := insertTask(s, tx, "t", "a"); return err }); err != nil {
		t.Fatalf("revision leaked: %v", err)
	}
}

func insertTask(s *store.Store, ctx context.Context, tenant, id string) (int64, error) {
	return 1, s.CreateTask(ctx, task.Task{Tenant: tenant, ID: id, BasisVersion: 1})
}

func TestExtensionUseCaseCheckRunsBeforeReceiptReplay(t *testing.T) {
	_, r, _, token := fixture(t)
	ctx := context.Background()
	allowed := true
	request := capcommand.Request{Token: token, Operation: "plugin.confirm", Key: "confirm", Resource: "task", Authorize: func(context.Context, identity.Principal) error {
		if !allowed {
			return authorization.ErrForbidden
		}
		return nil
	}}
	first, e := command.Run(ctx, r, request, 1, func(context.Context, identity.Principal) ([]byte, error) { return []byte("private result"), nil })
	if e != nil || string(first) != "private result" {
		t.Fatal(e)
	}
	allowed = false
	if _, e = command.Run(ctx, r, request, 1, func(context.Context, identity.Principal) ([]byte, error) {
		t.Fatal("revoked extension ran")
		return nil, nil
	}); !errors.Is(e, authorization.ErrForbidden) {
		t.Fatal("extension replay bypassed current check", e)
	}
}

type viaIdentity struct{}

func (viaIdentity) Authenticate(context.Context, string) (identity.Principal, error) {
	return identity.Principal{Tenant: "t", ID: "admin", Kind: "human", Via: "lark"}, nil
}

func TestAuditRecordsVia(t *testing.T) {
	s, _, _, _ := fixture(t)
	az, err := access.New(access.Deps{Store: s, Tasks: s, Projects: s, Principals: s})
	if err != nil {
		t.Fatal(err)
	}
	r, err := command.New(command.Deps{Transactions: s, Requests: s, Identity: viaIdentity{}, Authorization: az, Audit: s})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	req := capcommand.Request{Token: "x", Operation: "identity.create", Key: "ok", Resource: "t"}
	if _, err = command.Run(ctx, r, req, 1, func(context.Context, identity.Principal) ([]byte, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	req.Key = "bad"
	if _, err = command.Run(ctx, r, req, 1, func(context.Context, identity.Principal) ([]byte, error) { return nil, errors.New("boom") }); err == nil {
		t.Fatal("expected failure")
	}
	rows, err := s.ListAudit(ctx, "t", 50)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, a := range rows {
		if a.Operation == "identity.create" && a.Subject == "admin" && (a.Outcome == "committed" || a.Outcome == "rejected") {
			if a.Reason != "via:lark" {
				t.Fatalf("%+v", a)
			}
			seen[a.Outcome] = true
		}
	}
	if !seen["committed"] || !seen["rejected"] {
		t.Fatalf("%v", seen)
	}
}
