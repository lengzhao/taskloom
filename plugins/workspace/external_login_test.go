package workspace_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/identity"
	capsecurity "github.com/lengzhao/taskloom/cap/security"
	"github.com/lengzhao/taskloom/plugins/security"
	store "github.com/lengzhao/taskloom/plugins/storage/sql"
)

// externalPerson stands in for a person an external provider admitted.
func externalPerson(t *testing.T, db *store.Store, subject string, active bool) {
	t.Helper()
	e := db.Do(context.Background(), func(tx context.Context) error {
		if e := db.CreatePrincipal(tx, identity.Principal{Tenant: "t", ID: subject, Kind: "human"}); e != nil {
			return e
		}
		return db.SetMember(tx, az.Member{Tenant: "t", Subject: subject, Role: "member", Active: active})
	})
	if e != nil {
		t.Fatal(e)
	}
}

func TestPasswordPathsRejectExternalSubjects(t *testing.T) {
	_, sec, admin, db := fixtureWithStore(t)
	ctx := context.Background()
	if _, f := codeOf(sec.CreateUser(ctx, admin, "create", capsecurity.UserInput{Tenant: "t", Username: "lark:x", Password: "UserPassword123!"})); f != "Username" {
		t.Fatalf("create external user: field %q", f)
	}
	externalPerson(t, db, "lark:x", true)
	if _, f := codeOf(sec.SetPassword(ctx, admin, "set", capsecurity.PasswordInput{Tenant: "t", Subject: "lark:x", Password: "UserPassword123!"})); f != "Subject" {
		t.Fatalf("set external password: field %q", f)
	}
	// No path ever stores a password for an external subject, so changing one
	// fails the current-password check like any wrong password.
	if e := sec.ChangePassword(ctx, admin, "change", capsecurity.ChangePasswordInput{PasswordInput: capsecurity.PasswordInput{Tenant: "t", Subject: "lark:x", Password: "UserPassword123!"}}); !errors.Is(e, az.ErrForbidden) {
		t.Fatalf("change external password: %v", e)
	}
	if e := sec.Bootstrap(ctx, security.AdminInput{Tenant: "t2", Subject: "lark:y", Operator: "op", Reason: "r", Password: "AdminPassword123!"}); e == nil || !strings.Contains(e.Error(), "external") {
		t.Fatalf("bootstrap external subject: %v", e)
	}
}

func TestRecoverExternalSubjectRestoresAdminWithoutPassword(t *testing.T) {
	_, sec, _, db := fixtureWithStore(t)
	ctx := context.Background()
	externalPerson(t, db, "lark:ou_1", false)
	if e := sec.Recover(ctx, security.AdminInput{Tenant: "t", Subject: "lark:ou_1", Operator: "op", Reason: "all admins gone"}); e != nil {
		t.Fatal(e)
	}
	m, e := db.GetMember(ctx, "t", "lark:ou_1")
	if e != nil || m.Role != "admin" || !m.Active {
		t.Fatalf("member = %+v, %v", m, e)
	}
	if h, e := db.PasswordHash(ctx, "t", "lark:ou_1"); h != "" || (e != nil && !errors.Is(e, fault.ErrNotFound)) {
		t.Fatalf("password set: %q %v", h, e)
	}
	audit, e := db.ListAudit(ctx, "t", 10)
	if e != nil || len(audit) == 0 || audit[0].Operation != "identity.recover" || audit[0].Resource != "lark:ou_1" {
		t.Fatalf("audit = %+v, %v", audit, e)
	}
}

func operations(t *testing.T, db *store.Store) map[string]int {
	t.Helper()
	audit, e := db.ListAudit(context.Background(), "t", 100)
	if e != nil {
		t.Fatal(e)
	}
	ops := map[string]int{}
	for _, a := range audit {
		ops[a.Operation+" "+a.Resource]++
	}
	return ops
}

func TestExternalLoginProvisionsMember(t *testing.T) {
	s, sec, admin, db := fixtureWithStore(t)
	ctx := context.Background()
	start, e := s.Changes(ctx, admin, "")
	if e != nil {
		t.Fatal(e)
	}
	issued, e := sec.ExternalLogin(ctx, capsecurity.ExternalLoginInput{Subject: "lark:ou_1", Name: " 张三 "})
	if e != nil || issued.Secret == "" {
		t.Fatalf("login: %+v %v", issued, e)
	}
	v, e := s.Viewer(ctx, issued.Secret)
	if e != nil || v.Subject != "lark:ou_1" || v.Name != "张三" || v.CanAdmin || v.Kind != "human" {
		t.Fatalf("viewer = %+v, %v", v, e)
	}
	page, _ := s.Changes(ctx, admin, start.Cursor)
	access := 0
	for _, c := range page.Changes {
		if c.Kind == "access.changed" {
			access++
		}
	}
	if access != 1 {
		t.Fatalf("access changes = %d: %+v", access, page.Changes)
	}
	if ops := operations(t, db); ops["identity.create lark:ou_1"] != 1 || ops["identity.login lark:ou_1"] != 1 {
		t.Fatalf("audit = %v", ops)
	}
	// A later login creates nothing and announces nothing.
	if _, e = sec.ExternalLogin(ctx, capsecurity.ExternalLoginInput{Subject: "lark:ou_1"}); e != nil {
		t.Fatal(e)
	}
	if again, _ := s.Changes(ctx, admin, page.Cursor); len(again.Changes) != 0 {
		t.Fatalf("second login wrote events: %+v", again.Changes)
	}
	if ops := operations(t, db); ops["identity.create lark:ou_1"] != 1 || ops["identity.login lark:ou_1"] != 2 {
		t.Fatalf("audit = %v", ops)
	}
}

func TestExternalLoginKeepsEditedName(t *testing.T) {
	s, sec, admin, _ := fixtureWithStore(t)
	ctx := context.Background()
	if _, e := sec.ExternalLogin(ctx, capsecurity.ExternalLoginInput{Subject: "lark:ou_1", Name: "张三"}); e != nil {
		t.Fatal(e)
	}
	if e := sec.Rename(ctx, admin, "rename", capsecurity.RenameInput{Tenant: "t", Subject: "lark:ou_1", Name: "小张"}); e != nil {
		t.Fatal(e)
	}
	issued, e := sec.ExternalLogin(ctx, capsecurity.ExternalLoginInput{Subject: "lark:ou_1", Name: "张三"})
	if e != nil {
		t.Fatal(e)
	}
	if v, _ := s.Viewer(ctx, issued.Secret); v.Name != "小张" {
		t.Fatalf("name overwritten: %+v", v)
	}
}

func TestExternalLoginInvalidNameIsDropped(t *testing.T) {
	s, sec, _, _ := fixtureWithStore(t)
	ctx := context.Background()
	issued, e := sec.ExternalLogin(ctx, capsecurity.ExternalLoginInput{Subject: "lark:ou_1", Name: strings.Repeat("名", 65)})
	if e != nil {
		t.Fatal(e)
	}
	if v, _ := s.Viewer(ctx, issued.Secret); v.Name != "" {
		t.Fatalf("name = %q", v.Name)
	}
}

func TestExternalLoginRejects(t *testing.T) {
	_, sec, admin, db := fixtureWithStore(t)
	ctx := context.Background()
	for _, subject := range []string{"alice", "lark:a*", "lark:" + strings.Repeat("x", 124), "lark:a\nb", " lark:a"} {
		if _, e := sec.ExternalLogin(ctx, capsecurity.ExternalLoginInput{Subject: subject}); !errors.Is(e, identity.ErrUnauthenticated) {
			t.Fatalf("%q: %v", subject, e)
		}
		if _, e := db.Resolve(ctx, "t", subject); !errors.Is(e, fault.ErrNotFound) {
			t.Fatalf("%q left a principal: %v", subject, e)
		}
	}
	externalPerson(t, db, "lark:gone", false)
	if _, e := sec.ExternalLogin(ctx, capsecurity.ExternalLoginInput{Subject: "lark:gone"}); !errors.Is(e, identity.ErrUnauthenticated) {
		t.Fatalf("inactive: %v", e)
	}
	if m, _ := db.GetMember(ctx, "t", "lark:gone"); m.Active {
		t.Fatal("inactive member reactivated")
	}
	if e := sec.Create(ctx, admin, "bot", identity.Principal{Tenant: "t", ID: "lark:bot", Kind: "agent", OwnerID: "u"}); e != nil {
		t.Fatal(e)
	}
	if _, e := sec.ExternalLogin(ctx, capsecurity.ExternalLoginInput{Subject: "lark:bot"}); !errors.Is(e, identity.ErrUnauthenticated) {
		t.Fatalf("agent: %v", e)
	}
	// A second tenant makes the target ambiguous: nobody is provisioned.
	e := db.Do(ctx, func(tx context.Context) error {
		return db.CreatePrincipal(tx, identity.Principal{Tenant: "other", ID: "someone", Kind: "human"})
	})
	if e != nil {
		t.Fatal(e)
	}
	if _, e := sec.ExternalLogin(ctx, capsecurity.ExternalLoginInput{Subject: "lark:ou_2"}); !errors.Is(e, identity.ErrUnauthenticated) {
		t.Fatalf("two tenants: %v", e)
	}
	for _, tenant := range []string{"t", "other"} {
		if _, e := db.Resolve(ctx, tenant, "lark:ou_2"); !errors.Is(e, fault.ErrNotFound) {
			t.Fatalf("provisioned into %s: %v", tenant, e)
		}
	}
}

func TestExternalLoginConcurrentFirstLogin(t *testing.T) {
	s, sec, admin, _ := fixtureWithStore(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, e := sec.ExternalLogin(ctx, capsecurity.ExternalLoginInput{Subject: "lark:ou_9"})
			errs <- e
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	page, e := s.People(ctx, admin, az.MemberQuery{Subject: "lark:ou_9"})
	if e != nil || len(page.Items) != 1 {
		t.Fatalf("members = %+v, %v", page.Items, e)
	}
}
