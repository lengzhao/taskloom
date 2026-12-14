package security_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/identity"
	capsecurity "github.com/lengzhao/taskloom/cap/security"
)

func nameOf(t *testing.T, list []az.DirectoryMember, subject string) string {
	t.Helper()
	for _, m := range list {
		if m.Subject == subject {
			return m.Name
		}
	}
	t.Fatalf("%s not in directory", subject)
	return ""
}

func codeOf(err error) (code, field string) {
	var f *fault.Error
	if errors.As(err, &f) {
		return f.Code, f.Field
	}
	return "", ""
}

func TestRenameSelfAdminAndReplay(t *testing.T) {
	s, sec, admin, db := fixtureWithStore(t)
	ctx := context.Background()
	for _, name := range []string{"alice", "bob"} {
		if e := sec.CreateUser(ctx, admin, "create-"+name, capsecurity.UserInput{Tenant: "t", Username: name, Password: "UserPassword123!"}); e != nil {
			t.Fatal(e)
		}
	}
	alice, e := sec.Login(ctx, capsecurity.LoginInput{Tenant: "t", Username: "alice", Password: "UserPassword123!"})
	if e != nil {
		t.Fatal(e)
	}
	start, e := s.Changes(ctx, admin, "")
	if e != nil {
		t.Fatal(e)
	}
	if e = sec.Rename(ctx, admin, "rename-alice", capsecurity.RenameInput{Tenant: "t", Subject: "alice", Name: " 爱丽丝 "}); e != nil {
		t.Fatal(e)
	}
	page, e := s.People(ctx, admin, az.MemberQuery{Subject: "alice"})
	if e != nil || len(page.Items) != 1 || page.Items[0].Name != "爱丽丝" {
		t.Fatalf("renamed: %+v %v", page.Items, e)
	}
	if e = sec.Rename(ctx, alice.Secret, "alice-renames-bob", capsecurity.RenameInput{Tenant: "t", Subject: "bob", Name: "x"}); !errors.Is(e, az.ErrForbidden) {
		t.Fatalf("rename other: %v", e)
	}
	if e = sec.Rename(ctx, alice.Secret, "alice-self", capsecurity.RenameInput{Tenant: "t", Subject: "alice", Name: "小爱"}); e != nil {
		t.Fatalf("rename self: %v", e)
	}
	// Same key and name replays without a second event; another name conflicts.
	mid, _ := s.Changes(ctx, admin, start.Cursor)
	if e = sec.Rename(ctx, alice.Secret, "alice-self", capsecurity.RenameInput{Tenant: "t", Subject: "alice", Name: "小爱"}); e != nil {
		t.Fatalf("replay: %v", e)
	}
	after, _ := s.Changes(ctx, admin, mid.Cursor)
	if len(after.Changes) != 0 {
		t.Fatalf("replay wrote events: %+v", after.Changes)
	}
	if e = sec.Rename(ctx, alice.Secret, "alice-self", capsecurity.RenameInput{Tenant: "t", Subject: "alice", Name: "别名"}); !errors.Is(e, fault.ErrConflict) {
		t.Fatalf("reused key: %v", e)
	} else if code, _ := codeOf(e); code != fault.CodeIdempotencyKeyReused {
		t.Fatalf("reused key code: %v", e)
	}
	access := 0
	for _, c := range mid.Changes {
		if c.Kind == "access.changed" {
			access++
		}
	}
	if access < 2 {
		t.Fatalf("renames emitted %d access changes: %+v", access, mid.Changes)
	}
	if e = sec.Rename(ctx, admin, "too-long", capsecurity.RenameInput{Tenant: "t", Subject: "alice", Name: strings.Repeat("名", 65)}); !errors.Is(e, fault.ErrInput) {
		t.Fatalf("too long: %v", e)
	} else if _, field := codeOf(e); field != "Name" {
		t.Fatalf("too long field: %v", e)
	}
	if e = sec.Rename(ctx, admin, "missing", capsecurity.RenameInput{Tenant: "t", Subject: "nobody", Name: "x"}); !errors.Is(e, fault.ErrNotFound) {
		t.Fatalf("missing: %v", e)
	}
	// A subject of another tenant is not reachable from this one.
	if e = db.Do(ctx, func(tx context.Context) error {
		return db.CreatePrincipal(tx, identity.Principal{Tenant: "other", ID: "carol", Kind: "human"})
	}); e != nil {
		t.Fatal(e)
	}
	if e = sec.Rename(ctx, admin, "cross-tenant", capsecurity.RenameInput{Tenant: "t", Subject: "carol", Name: "x"}); !errors.Is(e, fault.ErrNotFound) {
		t.Fatalf("cross tenant: %v", e)
	}
	if e = sec.Rename(ctx, admin, "foreign-input", capsecurity.RenameInput{Tenant: "other", Subject: "carol", Name: "x"}); !errors.Is(e, az.ErrForbidden) {
		t.Fatalf("foreign tenant input: %v", e)
	}
}

func TestAdminRenamesInactiveMember(t *testing.T) {
	s, sec, admin := fixture(t)
	ctx := context.Background()
	if e := sec.CreateUser(ctx, admin, "create-bob", capsecurity.UserInput{Tenant: "t", Username: "bob", Password: "UserPassword123!"}); e != nil {
		t.Fatal(e)
	}
	if e := sec.SetMember(ctx, admin, "disable-bob", az.Member{Tenant: "t", Subject: "bob", Role: "member", Active: false}); e != nil {
		t.Fatal(e)
	}
	if e := sec.Rename(ctx, admin, "rename-bob", capsecurity.RenameInput{Tenant: "t", Subject: "bob", Name: "鲍勃"}); e != nil {
		t.Fatal(e)
	}
	page, e := s.People(ctx, admin, az.MemberQuery{Subject: "bob"})
	if e != nil || len(page.Items) != 0 {
		t.Fatalf("inactive listed: %+v %v", page.Items, e)
	}
	list, e := s.Members(ctx, admin)
	if e != nil || nameOf(t, list, "bob") != "鲍勃" {
		t.Fatalf("members: %+v %v", list, e)
	}
}

func TestCreateWithName(t *testing.T) {
	s, sec, admin := fixture(t)
	ctx := context.Background()
	if e := sec.CreateUser(ctx, admin, "create-li", capsecurity.UserInput{Tenant: "t", Username: "li", Password: "UserPassword123!", Name: "李雷"}); e != nil {
		t.Fatal(e)
	}
	if e := sec.Create(ctx, admin, "create-helper", identity.Principal{Tenant: "t", ID: "helper", Kind: "agent", OwnerID: "li", Name: "助手"}); e != nil {
		t.Fatal(e)
	}
	list, e := s.Members(ctx, admin)
	if e != nil || nameOf(t, list, "li") != "李雷" || nameOf(t, list, "helper") != "助手" {
		t.Fatalf("members: %+v %v", list, e)
	}
	if e = sec.CreateUser(ctx, admin, "bad-name", capsecurity.UserInput{Tenant: "t", Username: "bad", Password: "UserPassword123!", Name: "a\nb"}); !errors.Is(e, fault.ErrInput) {
		t.Fatalf("bad user name: %v", e)
	}
	if e = sec.Create(ctx, admin, "bad-agent", identity.Principal{Tenant: "t", ID: "bad", Kind: "agent", OwnerID: "li", Name: strings.Repeat("x", 65)}); !errors.Is(e, fault.ErrInput) {
		t.Fatalf("bad agent name: %v", e)
	}
}

func TestUniqueMemberNames(t *testing.T) {
	s, sec, admin, _ := fixtureWithStore(t)
	ctx := context.Background()
	for i, expected := range []string{"Alex", "alex(2)", "alex(3)", "alex(2)"} {
		id := []string{"a", "b", "c", "b"}[i]
		issued, e := sec.ExternalLogin(ctx, capsecurity.ExternalLoginInput{Subject: "lark:" + id, Name: []string{"Alex", " alex ", "alex", "changed"}[i]})
		if e != nil {
			t.Fatal(e)
		}
		v, e := s.Viewer(ctx, issued.Secret)
		if e != nil || v.Name != expected {
			t.Fatalf("%q %v", v.Name, e)
		}
	}
	if e := sec.Rename(ctx, admin, "collision", capsecurity.RenameInput{Tenant: "t", Subject: "lark:b", Name: " ALEX "}); !errors.Is(e, fault.ErrConflict) {
		t.Fatal(e)
	}
}
