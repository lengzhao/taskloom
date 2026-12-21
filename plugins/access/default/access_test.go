package access_test

import (
	"context"
	"errors"
	"testing"

	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/catalog"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/task"
	access "github.com/lengzhao/taskloom/plugins/access/default"
)

// Neither provider exposes a write method: access decisions cannot mutate facts.
type relations struct{}

func (relations) GetMember(context.Context, string, string) (az.Member, error) {
	return az.Member{Role: "member", Active: true}, nil
}
func (relations) HasParticipant(context.Context, az.Participant) (bool, error) { return false, nil }

type taskLookup struct{}

func (taskLookup) GetTask(_ context.Context, tenant, id string) (task.Task, error) {
	return task.Task{Tenant: tenant, ID: id, Owner: "owner"}, nil
}
func TestReadOnlyProvidersAreSufficient(t *testing.T) {
	s, e := access.New(access.Deps{Store: relations{}, Tasks: taskLookup{}, Projects: projects{}, Principals: people{}})
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	p := identity.Principal{Tenant: "t", ID: "owner", Kind: "human"}
	if e = s.Check(ctx, p, "task.plan", "task"); e != nil {
		t.Fatal(e)
	}
	p.ID = "other"
	if e = s.Check(ctx, p, "task.read", "task"); !errors.Is(e, az.ErrForbidden) {
		t.Fatal(e)
	}
}

func (relations) IsAssigned(context.Context, string, string, string) (bool, error) { return false, nil }
func (relations) AssignedBy(context.Context, string, string) (string, error)       { return "", nil }
func (relations) AgentsOf(context.Context, string, string) ([]az.MemberOption, error) {
	return nil, nil
}
func (relations) AgentParticipants(context.Context, string, string, string) ([]string, error) {
	return nil, nil
}

type fixedRelations struct {
	role                  string
	participant, assigned bool
	assigner              string
}

func (r fixedRelations) GetMember(context.Context, string, string) (az.Member, error) {
	return az.Member{Role: r.role, Active: true}, nil
}
func (r fixedRelations) HasParticipant(context.Context, az.Participant) (bool, error) {
	return r.participant, nil
}
func (r fixedRelations) IsAssigned(context.Context, string, string, string) (bool, error) {
	return r.assigned, nil
}
func (r fixedRelations) AssignedBy(context.Context, string, string) (string, error) {
	return r.assigner, nil
}
func (fixedRelations) AgentsOf(context.Context, string, string) ([]az.MemberOption, error) {
	return nil, nil
}
func (fixedRelations) AgentParticipants(context.Context, string, string, string) ([]string, error) {
	return nil, nil
}

// Task writes run without a separate task.read check, so every principal
// allowed a task write must also be allowed to read that task.
func TestTaskWritesImplyRead(t *testing.T) {
	ctx := context.Background()
	for _, role := range []string{"admin", "member"} {
		for _, participant := range []bool{false, true} {
			for _, assigned := range []bool{false, true} {
				for _, assigner := range []string{"", "owner", "other"} {
					s, e := access.New(access.Deps{Store: fixedRelations{role, participant, assigned, assigner}, Tasks: taskLookup{}, Projects: projects{}, Principals: people{}})
					if e != nil {
						t.Fatal(e)
					}
					for _, kind := range []string{"human", "agent"} {
						for _, id := range []string{"owner", "other"} {
							p := identity.Principal{Tenant: "t", ID: id, Kind: kind, CredentialID: "c"}
							read := s.Check(ctx, p, "task.read", "task")
							for _, op := range []string{"task.plan", "commit.append", "participant.set", "execution.assign", "execution.open", "result.submit", "result.review", "task.cancel", "task.owner"} {
								if s.Check(ctx, p, op, "task") == nil && read != nil {
									t.Fatalf("%s allowed without task.read: role=%s participant=%v assigned=%v assigner=%s kind=%s id=%s", op, role, participant, assigned, assigner, kind, id)
								}
							}
						}
					}
				}
			}
		}
	}
}

type projects struct{}

func (projects) GetProject(_ context.Context, tenant, id string) (catalog.Project, error) {
	if id != "p" {
		return catalog.Project{}, fault.ErrNotFound
	}
	return catalog.Project{Tenant: tenant, ID: id, Owner: "lead", Members: []string{"watcher"}}, nil
}

type filedTask struct{}

func (filedTask) GetTask(_ context.Context, tenant, id string) (task.Task, error) {
	return task.Task{Tenant: tenant, ID: id, Owner: "owner", ProjectID: "p"}, nil
}

// A project's owner and members take part in its tasks like participants:
// they read, comment and ask, but neither manage nor file elsewhere; only the
// project owner may also hand the task to another handler.
func TestProjectMembersActAsParticipants(t *testing.T) {
	ctx := context.Background()
	s, e := access.New(access.Deps{Store: relations{}, Tasks: filedTask{}, Projects: projects{}, Principals: people{}})
	if e != nil {
		t.Fatal(e)
	}
	for _, p := range []identity.Principal{{Tenant: "t", ID: "lead", Kind: "human"}, {Tenant: "t", ID: "watcher", Kind: "agent", CredentialID: "c"}} {
		for _, op := range []string{"task.read", "commit.append", "file.upload"} {
			if e := s.Check(ctx, p, op, "task"); e != nil {
				t.Fatal(p.ID, op, e)
			}
		}
		for _, op := range []string{"task.plan", "participant.set", "execution.assign", "task.cancel", "task.owner", "result.review"} {
			// The project's owner (a person) may change who handles a filed task.
			if op == "execution.assign" && p.ID == "lead" {
				if e := s.Check(ctx, p, op, "task"); e != nil {
					t.Fatal("project owner cannot reassign", e)
				}
				continue
			}
			if e := s.Check(ctx, p, op, "task"); !errors.Is(e, az.ErrForbidden) {
				t.Fatal(p.ID, op, "allowed", e)
			}
		}
	}
	if e := s.Check(ctx, identity.Principal{Tenant: "t", ID: "outsider", Kind: "human"}, "task.read", "task"); !errors.Is(e, az.ErrForbidden) {
		t.Fatal("non-member reads a filed task", e)
	}
}

// Filing into a project is for its people and administrators.
func TestProjectFiling(t *testing.T) {
	ctx := context.Background()
	s, e := access.New(access.Deps{Store: relations{}, Tasks: filedTask{}, Projects: projects{}, Principals: people{}})
	if e != nil {
		t.Fatal(e)
	}
	for id, want := range map[string]bool{"lead": true, "watcher": true, "outsider": false} {
		if got := s.Check(ctx, identity.Principal{Tenant: "t", ID: id, Kind: "human"}, "project.file", "p") == nil; got != want {
			t.Fatal(id, got)
		}
	}
	if e := s.Check(ctx, identity.Principal{Tenant: "t", ID: "lead", Kind: "human"}, "project.file", "missing"); !errors.Is(e, az.ErrForbidden) {
		t.Fatal("unknown project", e)
	}
	admin, _ := access.New(access.Deps{Store: fixedRelations{"admin", false, false, ""}, Tasks: filedTask{}, Projects: projects{}, Principals: people{}})
	if e := admin.Check(ctx, identity.Principal{Tenant: "t", ID: "boss", Kind: "human"}, "project.file", "p"); e != nil {
		t.Fatal("administrator", e)
	}
}

// The tenant roles serve modules that keep their own relation rules: any
// active member, person or Agent, is a tenant member; only an active human
// administrator is a tenant administrator; neither reaches another tenant.
func TestTenantRoles(t *testing.T) {
	member, _ := access.New(access.Deps{Store: fixedRelations{"member", false, false, ""}, Tasks: taskLookup{}, Projects: projects{}, Principals: people{}})
	admin, _ := access.New(access.Deps{Store: fixedRelations{"admin", false, false, ""}, Tasks: taskLookup{}, Projects: projects{}, Principals: people{}})
	cases := []struct {
		s       *access.Service
		p       identity.Principal
		op, res string
		allowed bool
	}{
		{member, identity.Principal{Tenant: "t", ID: "agent", Kind: "agent"}, az.OpTenantMember, "t", true},
		{member, identity.Principal{Tenant: "t", ID: "agent", Kind: "agent"}, az.OpTenantMember, "other", false},
		{member, identity.Principal{Tenant: "t", ID: "owner", Kind: "human"}, az.OpTenantAdmin, "t", false},
		{admin, identity.Principal{Tenant: "t", ID: "boss", Kind: "human"}, az.OpTenantAdmin, "t", true},
		{admin, identity.Principal{Tenant: "t", ID: "boss", Kind: "human"}, az.OpTenantAdmin, "other", false},
		{admin, identity.Principal{Tenant: "t", ID: "bot", Kind: "agent"}, az.OpTenantAdmin, "t", false},
		{admin, identity.Principal{Tenant: "t", ID: "boss", Kind: "human"}, "skill.manage", "c", false},
	}
	for _, c := range cases {
		err := c.s.Check(context.Background(), c.p, c.op, c.res)
		if (err == nil) != c.allowed {
			t.Errorf("%s %s on %s: %v", c.p.ID, c.op, c.res, err)
		}
	}
}

// Any active member, person or Agent, may create a task in its own tenant.
func TestTaskCreate(t *testing.T) {
	ctx := context.Background()
	s, e := access.New(access.Deps{Store: relations{}, Tasks: filedTask{}, Projects: projects{}, Principals: people{}})
	if e != nil {
		t.Fatal(e)
	}
	for _, kind := range []string{"human", "agent"} {
		if e := s.Check(ctx, identity.Principal{Tenant: "t", ID: "lead", Kind: kind}, "task.create", "t"); e != nil {
			t.Fatal(kind, e)
		}
		if e := s.Check(ctx, identity.Principal{Tenant: "t", ID: "lead", Kind: kind}, "task.create", "other"); !errors.Is(e, az.ErrForbidden) {
			t.Fatal("created in another tenant", kind, e)
		}
	}
	if e := s.Check(ctx, identity.Principal{Tenant: "t", ID: "lead", Kind: "service"}, "task.create", "t"); !errors.Is(e, az.ErrForbidden) {
		t.Fatal("unknown principal kind", e)
	}
}

type inactive struct{ fixedRelations }

func (inactive) GetMember(context.Context, string, string) (az.Member, error) {
	return az.Member{Role: "member", Active: false}, nil
}

// Only the identity itself or a human administrator may rename it.
func TestIdentityRename(t *testing.T) {
	ctx := context.Background()
	check := func(store az.Relations, p identity.Principal, target string) error {
		s, e := access.New(access.Deps{Store: store, Tasks: taskLookup{}, Projects: projects{}, Principals: people{}})
		if e != nil {
			t.Fatal(e)
		}
		return s.Check(ctx, p, "identity.rename", target)
	}
	member := fixedRelations{role: "member"}
	admin := fixedRelations{role: "admin"}
	for _, c := range []struct {
		name   string
		store  az.Relations
		p      identity.Principal
		target string
		ok     bool
	}{
		{"member renames self", member, identity.Principal{Tenant: "t", ID: "alice", Kind: "human"}, "alice", true},
		{"agent renames self", member, identity.Principal{Tenant: "t", ID: "bot", Kind: "agent", CredentialID: "c"}, "bot", true},
		{"member renames other", member, identity.Principal{Tenant: "t", ID: "alice", Kind: "human"}, "bob", false},
		{"admin renames other", admin, identity.Principal{Tenant: "t", ID: "root", Kind: "human"}, "bob", true},
		{"inactive self", inactive{}, identity.Principal{Tenant: "t", ID: "alice", Kind: "human"}, "alice", false},
	} {
		err := check(c.store, c.p, c.target)
		if (err == nil) != c.ok || (err != nil && !errors.Is(err, az.ErrForbidden)) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// agentWorld: "boss" owns the active Agent "bot"; "bot" may take part in the
// task and may be its handler. Nobody else takes part.
type agentWorld struct {
	participant, assigned bool
	agents                []string
}

func (agentWorld) GetMember(context.Context, string, string) (az.Member, error) {
	return az.Member{Role: "member", Active: true}, nil
}
func (w agentWorld) HasParticipant(_ context.Context, p az.Participant) (bool, error) {
	return p.Subject == "bot" && w.participant, nil
}
func (w agentWorld) IsAssigned(_ context.Context, _, _, subject string) (bool, error) {
	return subject == "bot" && w.assigned, nil
}
func (agentWorld) AssignedBy(context.Context, string, string) (string, error) { return "", nil }
func (w agentWorld) AgentsOf(_ context.Context, _, owner string) ([]az.MemberOption, error) {
	var out []az.MemberOption
	if owner == "boss" {
		for _, a := range w.agents {
			out = append(out, az.MemberOption{Subject: a, Kind: "agent", OwnerID: owner})
		}
	}
	return out, nil
}

func (w agentWorld) AgentParticipants(ctx context.Context, tenant, _, owner string) ([]string, error) {
	agents, _ := w.AgentsOf(ctx, tenant, owner)
	var out []string
	for _, a := range agents {
		if a.Subject == "bot" && w.participant {
			out = append(out, a.Subject)
		}
	}
	return out, nil
}

type botProjects struct{}

func (botProjects) GetProject(_ context.Context, tenant, id string) (catalog.Project, error) {
	return catalog.Project{Tenant: tenant, ID: id, Owner: "lead", Members: []string{"bot"}}, nil
}

// A person acts for their own active Agents: what a participant may do on a
// task the Agent may read, and handing on (or taking over) the work the Agent
// handles. Managing and accepting stay with the task's owner.
func TestOwnerActsForOwnAgents(t *testing.T) {
	ctx := context.Background()
	boss := identity.Principal{Tenant: "t", ID: "boss", Kind: "human"}
	participantOps := []string{"task.read", "commit.append", "file.upload"}
	never := []string{"task.plan", "participant.set", "task.cancel", "task.plan", "task.split", "task.owner", "task.tag", "result.review", "result.submit", "execution.open"}
	check := func(w agentWorld, tasks task.Reader, p identity.Principal, op string) error {
		s, e := access.New(access.Deps{Store: w, Tasks: tasks, Projects: botProjects{}, Principals: people{}})
		if e != nil {
			t.Fatal(e)
		}
		return s.Check(ctx, p, op, "task")
	}
	for _, c := range []struct {
		name          string
		w             agentWorld
		tasks         task.Reader
		reads, assign bool
	}{
		{"agent takes part", agentWorld{participant: true, agents: []string{"bot"}}, taskLookup{}, true, false},
		{"agent handles", agentWorld{participant: true, assigned: true, agents: []string{"bot"}}, taskLookup{}, true, true},
		{"agent reads through its project", agentWorld{agents: []string{"bot"}}, filedTask{}, true, false},
		{"handler removed from the task", agentWorld{assigned: true, agents: []string{"bot"}}, filedTask{}, true, false},
		{"agent outside the task", agentWorld{agents: []string{"bot"}}, taskLookup{}, false, false},
		{"agent deactivated", agentWorld{participant: true, assigned: true}, taskLookup{}, false, false},
	} {
		for _, op := range participantOps {
			if got := check(c.w, c.tasks, boss, op) == nil; got != c.reads {
				t.Errorf("%s: %s = %v", c.name, op, got)
			}
		}
		if got := check(c.w, c.tasks, boss, "execution.assign") == nil; got != c.assign {
			t.Errorf("%s: execution.assign = %v", c.name, got)
		}
		for _, op := range never {
			if e := check(c.w, c.tasks, boss, op); !errors.Is(e, az.ErrForbidden) {
				t.Errorf("%s: %s allowed", c.name, op)
			}
		}
	}
	// Ownership is not inherited the other way, nor by other people or Agents.
	w := agentWorld{participant: true, assigned: true, agents: []string{"bot"}}
	for _, p := range []identity.Principal{{Tenant: "t", ID: "stranger", Kind: "human"}, {Tenant: "t", ID: "boss", Kind: "agent", CredentialID: "c"}} {
		if e := check(w, taskLookup{}, p, "task.read"); !errors.Is(e, az.ErrForbidden) {
			t.Errorf("%s/%s reads through someone else's Agent", p.ID, p.Kind)
		}
	}
}

type people struct{}

func (people) Resolve(_ context.Context, tenant, subject string) (identity.Principal, error) {
	switch subject {
	case "agent-own":
		return identity.Principal{Tenant: tenant, ID: subject, Kind: "agent", OwnerID: "zs"}, nil
	case "agent-other":
		return identity.Principal{Tenant: tenant, ID: subject, Kind: "agent", OwnerID: "ls"}, nil
	case "ls", "zs", "boss":
		return identity.Principal{Tenant: tenant, ID: subject, Kind: "human"}, nil
	}
	return identity.Principal{}, fault.ErrNotFound
}

func TestAgentOwnerSelfService(t *testing.T) {
	ctx := context.Background()
	human := func(id string) identity.Principal { return identity.Principal{Tenant: "t", ID: id, Kind: "human"} }
	agent := identity.Principal{Tenant: "t", ID: "agent-own", Kind: "agent", OwnerID: "zs", CredentialID: "c"}
	member, admin := fixedRelations{role: "member"}, fixedRelations{role: "admin"}
	type tc struct {
		name   string
		store  az.Relations
		p      identity.Principal
		op     string
		target string
		ok     bool
	}
	var cases []tc
	cases = append(cases,
		tc{"member creates own", member, human("zs"), "agent.create", "zs", true},
		tc{"member creates for other", member, human("zs"), "agent.create", "ls", false},
		tc{"admin creates own", admin, human("boss"), "agent.create", "boss", true},
		tc{"agent creates", member, agent, "agent.create", "agent-own", false},
		tc{"agent renames self", member, agent, "identity.rename", "agent-own", true},
		tc{"agent issues self", member, agent, "agent.issue", "agent-own", false},
	)
	for _, op := range []string{"agent.issue", "agent.revoke", "agent.activate", "agent.rename", "identity.rename"} {
		cases = append(cases,
			tc{"owner " + op, member, human("zs"), op, "agent-own", true},
			tc{"other's agent " + op, member, human("zs"), op, "agent-other", false},
			tc{"human target " + op, member, human("zs"), op, "ls", false},
			tc{"missing target " + op, member, human("zs"), op, "ghost", false},
			tc{"inactive owner " + op, inactive{}, human("zs"), op, "agent-own", false},
		)
	}
	for _, op := range []string{"agent.issue", "agent.revoke", "agent.activate", "agent.rename"} {
		cases = append(cases, tc{"admin " + op, admin, human("boss"), op, "agent-other", true})
	}
	cases = append(cases, tc{"inactive create", inactive{}, human("zs"), "agent.create", "zs", false})
	for _, op := range []string{"credential.self.issue", "credential.self.revoke"} {
		cases = append(cases,
			tc{op + " own", member, human("zs"), op, "zs", true},
			tc{op + " admin own", admin, human("boss"), op, "boss", true},
			tc{op + " other", member, human("zs"), op, "ls", false},
			tc{op + " admin other", admin, human("boss"), op, "zs", false},
			tc{op + " agent", member, agent, op, "agent-own", false},
			tc{op + " inactive", inactive{}, human("zs"), op, "zs", false},
		)
	}
	cases = append(cases, tc{"legacy credential.self denied", member, human("zs"), "credential.self", "zs", false})
	for _, c := range cases {
		s, e := access.New(access.Deps{Store: c.store, Tasks: taskLookup{}, Projects: projects{}, Principals: people{}})
		if e != nil {
			t.Fatal(e)
		}
		err := s.Check(ctx, c.p, c.op, c.target)
		if (err == nil) != c.ok || (err != nil && !errors.Is(err, az.ErrForbidden)) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}
func (relations) HandlesProject(context.Context, string, string, string) (bool, error) {
	return false, nil
}
func (fixedRelations) HandlesProject(context.Context, string, string, string) (bool, error) {
	return false, nil
}
func (agentWorld) HandlesProject(context.Context, string, string, string) (bool, error) {
	return false, nil
}

func TestSiblingReadIsNeitherWriteNorWake(t *testing.T) {
	ctx := context.Background()
	p := identity.Principal{Tenant: "t", ID: "lean", Kind: "agent", OwnerID: "boss"}
	w := agentWorld{participant: true, agents: []string{"bot", "lean"}}
	s, err := access.New(access.Deps{Store: w, Tasks: taskLookup{}, Projects: projects{}, Principals: people{}})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Check(ctx, p, "task.read", "task"); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"commit.append", "result.review", "file.upload", "task.wake", "execution.assign", "task.cancel"} {
		if err = s.Check(ctx, p, op, "task"); !errors.Is(err, az.ErrForbidden) {
			t.Fatal(op, err)
		}
	}
	p.OwnerID = "ls"
	if err = s.Check(ctx, p, "task.read", "task"); !errors.Is(err, az.ErrForbidden) {
		t.Fatal("other user's agent", err)
	}
}
