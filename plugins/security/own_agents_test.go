package security_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"testing"
	"time"

	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/fault"
	capsecurity "github.com/lengzhao/taskloom/cap/security"
)

// owners adds members zs and ls to the env and returns their session credentials.
func owners(t *testing.T, v env) (zs, ls string) {
	t.Helper()
	ctx := context.Background()
	var out []string
	for _, name := range []string{"zs", "ls"} {
		if e := v.Security.CreateUser(ctx, v.Admin, "create-"+name, capsecurity.UserInput{Tenant: "t", Username: name, Password: "UserPassword123!"}); e != nil {
			t.Fatal(e)
		}
		s, e := v.Security.Login(ctx, capsecurity.LoginInput{Tenant: "t", Username: name, Password: "UserPassword123!"})
		if e != nil {
			t.Fatal(e)
		}
		out = append(out, s.Secret)
	}
	return out[0], out[1]
}

func expiry() time.Time { return time.Now().Add(24 * time.Hour) }

// usable reports whether secret authenticates and may still act in tenant t.
func usable(v env, secret string) bool {
	ctx := context.Background()
	p, e := v.Identity.Authenticate(ctx, secret)
	if e != nil {
		return false
	}
	return v.Authorization.Check(ctx, p, "task.create", "t") == nil
}

func TestCreateOwnAgent(t *testing.T) {
	v := newEnv(t)
	zs, _ := owners(t, v)
	ctx := context.Background()
	subject, e := v.Security.CreateOwnAgent(ctx, zs, "k1", "zs", "助手")
	if e != nil {
		t.Fatal(e)
	}
	if !regexp.MustCompile(`^agent-[0-9a-f]{12}$`).MatchString(subject) {
		t.Fatalf("subject %q", subject)
	}
	p, e := v.Store.Resolve(ctx, "t", subject)
	if e != nil || p.Kind != "agent" || p.OwnerID != "zs" || p.Name != "助手" {
		t.Fatalf("principal %+v %v", p, e)
	}
	m, e := v.Store.GetMember(ctx, "t", subject)
	if e != nil || !m.Active || m.Role != "member" {
		t.Fatalf("member %+v %v", m, e)
	}
	again, e := v.Security.CreateOwnAgent(ctx, zs, "k1", "zs", "助手")
	if e != nil || again != subject {
		t.Fatalf("replay %q %v", again, e)
	}
	if list, _ := v.Store.AgentsOf(ctx, "t", "zs"); len(list) != 1 {
		t.Fatalf("agents %+v", list)
	}
	if _, e = v.Security.CreateOwnAgent(ctx, zs, "k2", "zs", ""); e == nil {
		t.Fatal("empty name accepted")
	}
}

func TestCreateOwnAgentForOther(t *testing.T) {
	v := newEnv(t)
	zs, _ := owners(t, v)
	ctx := context.Background()
	if _, e := v.Security.CreateOwnAgent(ctx, zs, "k", "ls", "x"); !errors.Is(e, az.ErrForbidden) {
		t.Fatalf("member for other: %v", e)
	}
	// The own-agent path is strictly self, even for an administrator.
	if _, e := v.Security.CreateOwnAgent(ctx, v.Admin, "k", "zs", "x"); !errors.Is(e, az.ErrForbidden) {
		t.Fatalf("admin for other: %v", e)
	}
	if list, _ := v.Store.AgentsOf(ctx, "t", "zs"); len(list) != 0 {
		t.Fatalf("agents created: %+v", list)
	}
}

func TestCreateOwnAgentLimit(t *testing.T) {
	v := newEnv(t)
	zs, _ := owners(t, v)
	ctx := context.Background()
	var first string
	for i := 0; i < 10; i++ {
		s, e := v.Security.CreateOwnAgent(ctx, zs, fmt.Sprint("k", i), "zs", fmt.Sprint("a", i))
		if e != nil {
			t.Fatal(e)
		}
		if i == 0 {
			first = s
		}
	}
	_, e := v.Security.CreateOwnAgent(ctx, zs, "k10", "zs", "a10")
	if !errors.Is(e, fault.ErrConflict) {
		t.Fatalf("11th: %v", e)
	}
	if code, _ := codeOf(e); code != "agent_limit" {
		t.Fatalf("code: %v", e)
	}
	if e = v.Security.SetOwnAgentActive(ctx, zs, "off", first, false); e != nil {
		t.Fatal(e)
	}
	if _, e = v.Security.CreateOwnAgent(ctx, zs, "k11", "zs", "a11"); e != nil {
		t.Fatalf("after deactivation: %v", e)
	}
}

func TestIssueOwnAgent(t *testing.T) {
	v := newEnv(t)
	zs, ls := owners(t, v)
	ctx := context.Background()
	mine, _ := v.Security.CreateOwnAgent(ctx, zs, "c", "zs", "mine")
	theirs, _ := v.Security.CreateOwnAgent(ctx, ls, "c", "ls", "theirs")
	issued, e := v.Security.IssueOwnAgent(ctx, zs, "i", mine, expiry())
	if e != nil || issued.Secret == "" || issued.ID == "" {
		t.Fatalf("issue %+v %v", issued, e)
	}
	p, e := v.Identity.Authenticate(ctx, issued.Secret)
	if e != nil || p.ID != mine || p.Kind != "agent" {
		t.Fatalf("auth %+v %v", p, e)
	}
	if _, e = v.Security.IssueOwnAgent(ctx, zs, "j", theirs, expiry()); !errors.Is(e, az.ErrForbidden) {
		t.Fatalf("other's agent: %v", e)
	}
	again, e := v.Security.IssueOwnAgent(ctx, zs, "i", mine, issued.ExpiresAt)
	if e != nil || again.Secret != "" || again.ID != issued.ID {
		t.Fatalf("replay %+v %v", again, e)
	}
}

func TestIssueOwnAgentReplacesPrevious(t *testing.T) {
	v := newEnv(t)
	zs, _ := owners(t, v)
	ctx := context.Background()
	mine, _ := v.Security.CreateOwnAgent(ctx, zs, "c", "zs", "mine")
	exp := expiry()
	a, e := v.Security.IssueOwnAgent(ctx, zs, "i1", mine, exp)
	if e != nil {
		t.Fatal(e)
	}
	b, e := v.Security.IssueOwnAgent(ctx, zs, "i2", mine, exp)
	if e != nil {
		t.Fatal(e)
	}
	if usable(v, a.Secret) || !usable(v, b.Secret) {
		t.Fatal("old credential must fail, new must work")
	}
	again, e := v.Security.IssueOwnAgent(ctx, zs, "i2", mine, exp)
	if e != nil || again.ID != b.ID || again.Secret != "" || !usable(v, b.Secret) {
		t.Fatalf("replay %+v %v", again, e)
	}
}

func TestRevokeOwnAgent(t *testing.T) {
	v := newEnv(t)
	zs, _ := owners(t, v)
	ctx := context.Background()
	mine, _ := v.Security.CreateOwnAgent(ctx, zs, "c", "zs", "mine")
	b, _ := v.Security.IssueOwnAgent(ctx, zs, "i2", mine, expiry())
	if !usable(v, b.Secret) {
		t.Fatal("issued credential unusable")
	}
	if e := v.Security.RevokeOwnAgent(ctx, zs, "r", mine); e != nil {
		t.Fatal(e)
	}
	if _, e := v.Identity.Authenticate(ctx, b.Secret); e == nil {
		t.Fatal("revoked credential authenticates")
	}
}

func TestSetOwnAgentActive(t *testing.T) {
	v := newEnv(t)
	zs, _ := owners(t, v)
	ctx := context.Background()
	mine, _ := v.Security.CreateOwnAgent(ctx, zs, "c", "zs", "mine")
	c, _ := v.Security.IssueOwnAgent(ctx, zs, "i", mine, expiry())
	if e := v.Security.SetOwnAgentActive(ctx, zs, "off", mine, false); e != nil {
		t.Fatal(e)
	}
	if usable(v, c.Secret) {
		t.Fatal("inactive agent still usable")
	}
	if _, e := v.Security.IssueOwnAgent(ctx, zs, "i2", mine, expiry()); !errors.Is(e, az.ErrForbidden) {
		t.Fatalf("issue to inactive: %v", e)
	}
	if e := v.Security.SetOwnAgentActive(ctx, zs, "on", mine, true); e != nil {
		t.Fatal(e)
	}
	if !usable(v, c.Secret) {
		t.Fatal("reactivated agent unusable")
	}
	if m, _ := v.Store.GetMember(ctx, "t", mine); m.Role != "member" || !m.Active {
		t.Fatalf("member %+v", m)
	}
	if e := v.Security.SetOwnAgentActive(ctx, zs, "human", "ls", false); !errors.Is(e, az.ErrForbidden) {
		t.Fatalf("human target: %v", e)
	}
}

func TestAgentCannotSelfManage(t *testing.T) {
	v := newEnv(t)
	zs, _ := owners(t, v)
	ctx := context.Background()
	mine, _ := v.Security.CreateOwnAgent(ctx, zs, "c", "zs", "mine")
	c, _ := v.Security.IssueOwnAgent(ctx, zs, "i", mine, expiry())
	if _, e := v.Security.IssueOwnAgent(ctx, c.Secret, "self", mine, expiry()); !errors.Is(e, az.ErrForbidden) {
		t.Fatalf("agent self-issue: %v", e)
	}
	if _, e := v.Security.CreateOwnAgent(ctx, c.Secret, "self", mine, "x"); !errors.Is(e, az.ErrForbidden) {
		t.Fatalf("agent create: %v", e)
	}
}

func TestReactivateOwnAgentLimit(t *testing.T) {
	v := newEnv(t)
	zs, _ := owners(t, v)
	ctx := context.Background()
	var first, last string
	for i := 0; i < 10; i++ {
		s, e := v.Security.CreateOwnAgent(ctx, zs, fmt.Sprint("k", i), "zs", fmt.Sprint("a", i))
		if e != nil {
			t.Fatal(e)
		}
		if i == 0 {
			first = s
		}
		last = s
	}
	if e := v.Security.SetOwnAgentActive(ctx, zs, "off", first, false); e != nil {
		t.Fatal(e)
	}
	if _, e := v.Security.CreateOwnAgent(ctx, zs, "k10", "zs", "a10"); e != nil {
		t.Fatal(e)
	}
	if e := v.Security.SetOwnAgentActive(ctx, zs, "on", first, true); !errors.Is(e, fault.ErrConflict) {
		t.Fatalf("re-enable over cap: %v", e)
	}
	// An administrator's re-enable is capped by the owner's count too.
	if e := v.Security.SetOwnAgentActive(ctx, v.Admin, "admin-on", first, true); !errors.Is(e, fault.ErrConflict) {
		t.Fatalf("admin re-enable over cap: %v", e)
	}
	if e := v.Security.SetOwnAgentActive(ctx, zs, "still-on", last, true); e != nil {
		t.Fatalf("re-enable active: %v", e)
	}
}

func TestAgentNamePerOwner(t *testing.T) {
	v := newEnv(t)
	zs, ls := owners(t, v)
	ctx := context.Background()
	for _, a := range []struct{ token, owner string }{{zs, "zs"}, {ls, "ls"}} {
		if _, e := v.Security.CreateOwnAgent(ctx, a.token, "bot-"+a.owner, a.owner, "Bot"); e != nil {
			t.Fatal(e)
		}
	}
	if _, e := v.Security.CreateOwnAgent(ctx, zs, "duplicate", "zs", " bot "); !errors.Is(e, fault.ErrConflict) {
		t.Fatal(e)
	}
	id, e := v.Security.CreateOwnAgent(ctx, zs, "other", "zs", "Other")
	if e != nil {
		t.Fatal(e)
	}
	if e = v.Security.RenameOwnAgent(ctx, zs, "rename", id, "BOT"); !errors.Is(e, fault.ErrConflict) {
		t.Fatal(e)
	}
}

func TestCreateOwnAgentProfile(t *testing.T) {
	v := newEnv(t)
	zs, _ := owners(t, v)
	ctx := t.Context()
	profile := capsecurity.AgentProfile{Name: "助手", Description: "公开描述", Prompt: "第一行\n第二行"}
	create := func() (string, error) { return v.Security.CreateOwnAgentProfile(ctx, zs, "profile", "zs", profile) }
	id, err := create()
	if err != nil {
		t.Fatal(err)
	}
	if again, e := create(); e != nil || again != id {
		t.Fatal(again, e)
	}
	role, err := v.Store.AgentPrompt(ctx, "t", id)
	if err != nil || role.Prompt != profile.Prompt || role.PromptVersion != 1 {
		t.Fatal(role, err)
	}
	agents, err := v.Store.ListOwnedAgents(ctx, "t", "zs")
	if err != nil || len(agents) != 1 || agents[0].Description != profile.Description || agents[0].DescriptionVersion != 1 {
		t.Fatal(agents, err)
	}
	people, err := v.Store.ListActiveMembers(ctx, "t", az.MemberQuery{Subject: id, Limit: 1})
	if err != nil || len(people) != 1 || people[0].Description != profile.Description {
		t.Fatal(people, err)
	}
	if err = v.Security.SetDescription(ctx, zs, "edit", id, "更新描述", 1); err != nil {
		t.Fatal(err)
	}
	profile.Prompt = "不同内容"
	if _, err = create(); !errors.Is(err, fault.ErrConflict) {
		t.Fatal(err)
	}
	profile.Name = "无效"
	profile.Prompt = "x\x00"
	if _, err = v.Security.CreateOwnAgentProfile(ctx, zs, "invalid", "zs", profile); err == nil {
		t.Fatal("accepted invalid prompt")
	}
	agents, err = v.Store.ListOwnedAgents(ctx, "t", "zs")
	if err != nil || len(agents) != 1 || agents[0].DescriptionVersion != 2 {
		t.Fatal(agents, err)
	}
}

func TestRuntimeChoiceOwnerVersionAndAgentReport(t *testing.T) {
	v := newEnv(t)
	owner, other := owners(t, v)
	ctx := t.Context()
	choice := az.RuntimeChoice{Runtime: "codex", Model: "small", Effort: "low"}
	id, err := v.Security.CreateOwnAgentProfile(ctx, owner, "create", "zs", capsecurity.AgentProfile{Name: "Swift", RuntimeChoice: choice})
	if err != nil {
		t.Fatal(err)
	}
	read := func() az.AgentPrompt {
		r, e := v.Store.AgentPrompt(ctx, "t", id)
		if e != nil {
			t.Fatal(e)
		}
		return r
	}
	if got := read(); got.RuntimeChoice != choice || got.RuntimeVersion != 1 || got.PromptVersion != 0 {
		t.Fatal(got)
	}
	if v.Security.SetRuntime(ctx, other, "wrong", id, choice, 1) == nil {
		t.Fatal("other owner edited settings")
	}
	agent, e := v.Security.IssueOwnAgent(ctx, owner, "issue", id, time.Now().Add(time.Hour))
	if e != nil {
		t.Fatal(e)
	}
	if v.Security.SetRuntime(ctx, agent.Secret, "self", id, choice, 1) == nil {
		t.Fatal("agent edited own settings")
	}
	report := `{"Confirmed":true,"Model":"small","Effort":"low"}`
	if e = v.Security.ReportRuntime(ctx, agent.Secret, "report", id, report, 1); e != nil {
		t.Fatal(e)
	}
	var got az.RuntimeObservation
	if json.Unmarshal([]byte(read().RuntimeReport), &got) != nil || !got.Confirmed || got.Model != "small" || got.ObservedAt == "" {
		t.Fatal("missing observation")
	}
	for i, bad := range []string{`{"Confirmed":true,"Model":"wrong"}`, `{"Confirmed":false,"Probe":true}`} {
		if e = v.Security.ReportRuntime(ctx, agent.Secret, fmt.Sprintf("stale-%d", i), id, bad, 1); e == nil {
			t.Fatal("accepted incompatible or late probe")
		}
	}
	if e = v.Security.SetRuntime(ctx, owner, "clear", id, az.RuntimeChoice{Runtime: "codex"}, 1); e != nil {
		t.Fatal(e)
	}
	if v.Security.ReportRuntime(ctx, agent.Secret, "late", id, report, 1) == nil {
		t.Fatal("accepted stale report")
	}
	if v.Security.SetRuntime(ctx, owner, "late-edit", id, choice, 1) == nil {
		t.Fatal("lost update")
	}
	if got := read(); got.Model != "" || got.RuntimeVersion != 2 || got.RuntimeReport != "" {
		t.Fatal(got)
	}
}

func TestLarkOwnerMentionSelfOnly(t *testing.T) {
	v := newEnv(t)
	owner, other := owners(t, v)
	ctx := t.Context()
	set := func(token, key string, enabled bool, version int64) error {
		return v.Security.SetLarkOwnerMention(ctx, token, key, "zs", enabled, version)
	}
	check := func(muted bool, version int64) {
		rows, err := v.Store.ListActiveMembers(ctx, "t", az.MemberQuery{Subject: "zs"})
		if err != nil || len(rows) != 1 || rows[0].LarkOwnerMuted != muted || rows[0].LarkMentionVersion != version {
			t.Fatalf("%+v %v", rows, err)
		}
	}
	check(false, 0)
	for range 2 {
		if err := set(owner, "off", false, 0); err != nil {
			t.Fatal(err)
		}
	}
	if set(other, "wrong", true, 1) == nil || set(owner, "stale", true, 0) == nil {
		t.Fatal("unauthorized or stale write")
	}
	check(true, 1)
	if err := set(owner, "on", true, 1); err != nil {
		t.Fatal(err)
	}
	check(false, 2)
}
