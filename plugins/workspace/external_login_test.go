package workspace_test

import (
	"context"
	"errors"
	"strings"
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
	if _, f := codeOf(sec.ChangePassword(ctx, admin, "change", capsecurity.ChangePasswordInput{PasswordInput: capsecurity.PasswordInput{Tenant: "t", Subject: "lark:x", Password: "UserPassword123!"}})); f != "Subject" {
		t.Fatalf("change external password: field %q", f)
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
