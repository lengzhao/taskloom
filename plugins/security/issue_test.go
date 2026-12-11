package security_test

import (
	"context"
	"testing"

	capsecurity "github.com/lengzhao/taskloom/cap/security"
	"github.com/lengzhao/taskloom/plugins/security"
)

func TestIssueReplacesPrevious(t *testing.T) {
	v := newEnv(t)
	zs, _ := owners(t, v)
	ctx := context.Background()
	agent, e := v.Security.CreateOwnAgent(ctx, zs, "c", "zs", "bot")
	if e != nil {
		t.Fatal(e)
	}
	exp := expiry()
	issue := func(key, subject string) capsecurity.Issued {
		t.Helper()
		out, e := v.Security.Issue(ctx, v.Admin, key, capsecurity.IssueInput{Tenant: "t", Subject: subject, ExpiresAt: exp})
		if e != nil {
			t.Fatal(e)
		}
		return out
	}
	a, b := issue("a1", agent), issue("a2", agent)
	if usable(v, a.Secret) || !usable(v, b.Secret) {
		t.Fatal("agent: old credential must fail, new must work")
	}
	// A replay of the second request ("a2") must not revoke the newer credential.
	if again := issue("a2", agent); again.Secret != "" || !usable(v, b.Secret) {
		t.Fatal("replay revoked or redisclosed")
	}
	// People: issued credential replaced, login session untouched.
	pa := issue("p1", "zs")
	session, e := v.Security.Login(ctx, capsecurity.LoginInput{Tenant: "t", Username: "zs", Password: "UserPassword123!"})
	if e != nil {
		t.Fatal(e)
	}
	pb := issue("p2", "zs")
	if usable(v, pa.Secret) || !usable(v, pb.Secret) || !usable(v, session.Secret) || !usable(v, zs) {
		t.Fatal("person: old issued must fail; new issued and sessions must work")
	}
}

func TestEnrollAgentReplacesPrevious(t *testing.T) {
	v := newEnv(t)
	owners(t, v)
	ctx := context.Background()
	in := security.AgentEnrollment{Tenant: "t", Subject: "bot", Owner: "zs", Operator: "op", Reason: "test", ExpiresAt: expiry()}
	a, e := v.Security.EnrollAgent(ctx, in)
	if e != nil {
		t.Fatal(e)
	}
	b, e := v.Security.EnrollAgent(ctx, in)
	if e != nil {
		t.Fatal(e)
	}
	if usable(v, a.Secret) || !usable(v, b.Secret) {
		t.Fatal("first enrolment must be replaced by the second")
	}
}
