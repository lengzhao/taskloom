package directory_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/identity"
	capsecurity "github.com/lengzhao/taskloom/cap/security"
	"github.com/lengzhao/taskloom/plugins/directory"
	"github.com/lengzhao/taskloom/plugins/security"
)

func TestPeopleListsActiveMembersToActiveMembers(t *testing.T) {
	env := newEnv(t)
	sec, admin, db := env.Security, env.Admin, env.Store
	s, e := directory.New(directory.Config{}, directory.Deps{Transactions: db, Identity: env.Identity, Authorization: env.Authorization, Members: db})
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	for _, name := range []string{"owner", "guest"} {
		if e := sec.CreateUser(ctx, admin, "create-"+name, capsecurity.UserInput{Tenant: "t", Username: name, Password: testPassword}); e != nil {
			t.Fatal(e)
		}
	}
	if e := sec.Create(ctx, admin, "create-agent", identity.Principal{Tenant: "t", ID: "agent", Kind: "agent", OwnerID: "owner"}); e != nil {
		t.Fatal(e)
	}
	issue := func(id string) string {
		t.Helper()
		v, e := sec.Login(ctx, capsecurity.LoginInput{Tenant: "t", Username: id, Password: testPassword})
		if e != nil {
			t.Fatal(e)
		}
		return v.Secret
	}
	owner, guest := issue("owner"), issue("guest")
	agentCredential, e := sec.Issue(ctx, admin, "agent-credential", capsecurity.IssueInput{Tenant: "t", Subject: "agent", ExpiresAt: time.Now().Add(time.Hour)})
	if e != nil {
		t.Fatal(e)
	}
	all := az.MemberQuery{}
	// Any active member, an Agent included, reads the whole directory.
	for _, token := range []string{admin, owner, guest, agentCredential.Secret} {
		page, e := s.People(ctx, token, all)
		list := page.Items
		if e != nil || len(list) != 4 || page.Next != "" {
			t.Fatalf("people: %+v %v", list, e)
		}
		found := false
		for _, m := range list {
			if m.Subject == "agent" && m.Kind == "agent" && m.OwnerID == "owner" {
				found = true
			}
		}
		if !found {
			t.Fatal("missing agent metadata")
		}
	}
	// Search, kind and paging narrow the same ordered directory.
	if p, e := s.People(ctx, owner, az.MemberQuery{Search: "UES"}); e != nil || len(p.Items) != 1 || p.Items[0].Subject != "guest" {
		t.Fatal("search", p, e)
	}
	if p, e := s.People(ctx, owner, az.MemberQuery{Search: "%"}); e != nil || len(p.Items) != 0 {
		t.Fatal("wildcard not literal", p, e)
	}
	if p, e := s.People(ctx, owner, az.MemberQuery{Kind: "agent"}); e != nil || len(p.Items) != 1 || p.Items[0].Subject != "agent" {
		t.Fatal("kind", p, e)
	}
	if _, e := s.People(ctx, owner, az.MemberQuery{Kind: "robot"}); !errors.Is(e, fault.ErrInput) {
		t.Fatal("bad kind", e)
	}
	seen := []string{}
	for q := (az.MemberQuery{Limit: 3}); ; {
		p, e := s.People(ctx, owner, q)
		if e != nil {
			t.Fatal(e)
		}
		for _, m := range p.Items {
			seen = append(seen, m.Subject)
		}
		if p.Next == "" {
			break
		}
		q.After = p.Next
	}
	if strings.Join(seen, ",") != "agent,guest,owner,u" {
		t.Fatal("pages", seen)
	}
	if e = sec.SetMember(ctx, admin, "disable-agent", az.Member{Tenant: "t", Subject: "agent", Role: "member", Active: false}); e != nil {
		t.Fatal(e)
	}
	if _, e = s.People(ctx, agentCredential.Secret, all); !errors.Is(e, az.ErrForbidden) {
		t.Fatal("inactive agent reads directory", e)
	}
	page, e := s.People(ctx, owner, all)
	list := page.Items
	if e != nil || len(list) != 3 {
		t.Fatalf("inactive candidate: %+v %v", list, e)
	}
	if e = db.Do(ctx, func(tx context.Context) error {
		return db.CreatePrincipal(tx, identity.Principal{Tenant: "other", ID: "foreign", Kind: "human"})
	}); e != nil {
		t.Fatal(e)
	}
	if e := sec.Recover(ctx, security.AdminInput{Tenant: "other", Subject: "foreign", Operator: "test", Reason: "isolation test", Password: testPassword}); e != nil {
		t.Fatal(e)
	}
	foreign, e := sec.Login(ctx, capsecurity.LoginInput{Tenant: "other", Username: "foreign", Password: testPassword})
	if e != nil {
		t.Fatal(e)
	}
	// A foreign tenant's member reads only its own tenant's directory.
	if other, e := s.People(ctx, foreign.Secret, all); e != nil || len(other.Items) != 1 || other.Items[0].Subject != "foreign" {
		t.Fatal("cross-tenant directory", other, e)
	}
	page, e = s.People(ctx, owner, all)
	if list = page.Items; e != nil || len(list) != 3 {
		t.Fatalf("cross-tenant member leaked: %+v %v", list, e)
	}
	if e = sec.SetMember(ctx, admin, "disable-owner", az.Member{Tenant: "t", Subject: "owner", Role: "member", Active: false}); e != nil {
		t.Fatal(e)
	}
	if _, e = s.People(ctx, owner, all); !errors.Is(e, az.ErrForbidden) {
		t.Fatal("revoked owner", e)
	}
}

func TestOwnAgentsRequiresHuman(t *testing.T) {
	env := newEnv(t)
	sec, admin, db := env.Security, env.Admin, env.Store
	s, e := directory.New(directory.Config{}, directory.Deps{Transactions: db, Identity: env.Identity, Authorization: env.Authorization, Members: db})
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	for _, name := range []string{"owner", "other"} {
		if e := sec.CreateUser(ctx, admin, "create-"+name, capsecurity.UserInput{Tenant: "t", Username: name, Password: testPassword}); e != nil {
			t.Fatal(e)
		}
	}
	for id, owner := range map[string]string{"a1": "owner", "a2": "owner", "a3": "other"} {
		if e := sec.Create(ctx, admin, "create-"+id, identity.Principal{Tenant: "t", ID: id, Kind: "agent", OwnerID: owner}); e != nil {
			t.Fatal(e)
		}
	}
	if e = sec.SetMember(ctx, admin, "disable-a2", az.Member{Tenant: "t", Subject: "a2", Role: "member", Active: false}); e != nil {
		t.Fatal(e)
	}
	v, e := sec.Login(ctx, capsecurity.LoginInput{Tenant: "t", Username: "owner", Password: testPassword})
	if e != nil {
		t.Fatal(e)
	}
	got, e := s.OwnAgents(ctx, v.Secret)
	if e != nil || len(got) != 2 || got[0].Subject != "a1" || !got[0].Active || got[1].Subject != "a2" || got[1].Active {
		t.Fatalf("own agents = %+v, %v", got, e)
	}
	agent, e := sec.Issue(ctx, admin, "a1-credential", capsecurity.IssueInput{Tenant: "t", Subject: "a1", ExpiresAt: time.Now().Add(time.Hour)})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.OwnAgents(ctx, agent.Secret); !errors.Is(e, az.ErrForbidden) {
		t.Fatalf("agent lists agents = %v", e)
	}
}
