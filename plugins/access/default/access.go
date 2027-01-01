package access

import (
	"context"
	"errors"

	"github.com/lengzhao/pluginkit"
	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/catalog"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/task"
)

type Deps struct {
	Store az.Relations `json:"store"`
	Tasks task.Reader  `json:"tasks"`
	// Projects grants a project's owner and members what a participant has
	// on every task filed under it.
	Projects catalog.ProjectReader `json:"projects"`
	// Principals resolves a subject's kind and owner for Agent self-service.
	Principals identity.PrincipalReader `json:"principals"`
}
type Service struct{ d Deps }

func init() {
	pluginkit.Register("access/default", func(_ struct{}, d Deps) (*Service, error) { return New(d) })
}
func New(d Deps) (*Service, error) {
	if d.Store == nil || d.Tasks == nil || d.Projects == nil || d.Principals == nil {
		return nil, errors.New("membership, tasks, projects and principals required")
	}
	return &Service{d}, nil
}
func (s *Service) Check(ctx context.Context, p identity.Principal, op, resource string) error {
	if p.Tenant == "" || p.ID == "" {
		return az.ErrForbidden
	}
	m, e := s.d.Store.GetMember(ctx, p.Tenant, p.ID)
	if errors.Is(e, fault.ErrNotFound) {
		return az.ErrForbidden
	}
	if e != nil {
		return e
	}
	if !m.Active || (m.Role != "admin" && m.Role != "member") {
		return az.ErrForbidden
	}
	// Reviewer edits reauthorize the current reviewer even on idempotent replay.
	if op == "task.wait.review" || op == "task.wait.review.clear" {
		op = "result.review"
	}
	// Clearing an execution wait follows the same authority as reassignment.
	if op == "task.wait.clear" {
		op = "execution.assign"
	}
	switch op {
	case az.OpTenantMember:
		if resource == p.Tenant {
			return nil
		}
		return az.ErrForbidden
	case az.OpTenantAdmin, "audit.read", "space.edit", "identity.create", "identity.issue", "identity.revoke", "identity.password", "member.set":
		if resource == p.Tenant && m.Role == "admin" && p.Kind == "human" {
			return nil
		}
		return az.ErrForbidden
	case "account.lark-mention":
		if p.Kind == "human" && resource == p.ID {
			return nil
		}
		return az.ErrForbidden
	case "agent.runtime.report":
		if p.Kind == "agent" && resource == p.ID {
			return nil
		}
		return az.ErrForbidden
	case "agent.runtime", "agent.prompt":
		return s.ownsAgent(ctx, p, m.Role == "admin", resource, true)
	case "member.describe":
		if p.Kind == "human" && resource == p.ID {
			return nil
		}
		return s.ownsAgent(ctx, p, m.Role == "admin", resource, true)
	case "identity.rename":
		// Resource is the target subject. The command resolves it within the
		// caller's tenant, so an administrator reaches only their own tenant.
		if resource == p.ID || (m.Role == "admin" && p.Kind == "human") {
			return nil
		}
		return s.ownsAgent(ctx, p, m.Role == "admin", resource, false)
	case "agent.create":
		// Agents are created under the caller's own name; only a person does it.
		if p.Kind == "human" && (resource == p.ID || m.Role == "admin") {
			return nil
		}
		return az.ErrForbidden
	case "credential.self.issue", "credential.self.revoke":
		// A person manages only their own personal credential, even an administrator.
		if p.Kind == "human" && resource == p.ID {
			return nil
		}
		return az.ErrForbidden
	case "agent.issue", "agent.revoke", "agent.activate", "agent.rename":
		return s.ownsAgent(ctx, p, m.Role == "admin", resource, false)
	case "tasks.list":
		// Any active member may list; each task is still filtered by task.read.
		if resource == p.Tenant {
			return nil
		}
		return az.ErrForbidden
	case "project.file":
		// Filing a task under a project shares it with the project's people,
		// so only those who belong to the project, or administrators, file there.
		if m.Role == "admin" && p.Kind == "human" {
			return nil
		}
		project, e := s.d.Projects.GetProject(ctx, p.Tenant, resource)
		if errors.Is(e, fault.ErrNotFound) {
			return az.ErrForbidden
		}
		if e != nil {
			return e
		}
		if project.Includes(p.ID) {
			return nil
		}
		return az.ErrForbidden
	case "task.create":
		// Any active member, person or Agent, may create a task; a subtask
		// also needs task.plan or, for an Agent, task.split on the parent.
		if resource == p.Tenant && (p.Kind == "human" || p.Kind == "agent") {
			return nil
		}
		return az.ErrForbidden
	case "task.wake", "task.wait", "task.owner", "task.tag", "task.read", "commit.append", "file.upload", "participant.set", "execution.open", "execution.assign", "result.submit", "result.review", "review.delegate", "task.cancel", "task.plan", "task.split":
		t, e := s.d.Tasks.GetTask(ctx, p.Tenant, resource)
		if errors.Is(e, fault.ErrNotFound) {
			return az.ErrForbidden
		}
		if e != nil {
			return e
		}
		if op == "task.wake" {
			return s.wake(ctx, p, t)
		}
		if op == "review.delegate" {
			if p.Kind == "human" && p.ID == t.Owner {
				return nil
			}
			return az.ErrForbidden
		}
		if op == "result.review" {
			if p.ID == t.Reviewer() {
				return nil
			}
			return az.ErrForbidden
		}
		if op == "task.split" && p.Kind != "agent" {
			return az.ErrForbidden // people split through task.create and task.plan
		}
		if t.Owner == p.ID || (p.Kind == "human" && m.Role == "admin") {
			return nil
		}
		if op == "task.wait" {
			assigned, err := s.d.Store.IsAssigned(ctx, p.Tenant, t.ID, p.ID)
			if err != nil {
				return err
			}
			if !assigned {
				return az.ErrForbidden
			}
		}
		if op == "execution.assign" {
			// Besides owner and administrators, a handover may come from the
			// current handler (person or Agent, still participating), from whoever
			// made the current assignment, or from the owner of the task's project.
			ok, err := s.mayReassign(ctx, p, t)
			if err != nil {
				return err
			}
			if ok {
				return nil
			}
		}
		// A handover decides who answers for the task: it stays with the owner
		// and administrators.
		if op == "participant.set" || op == "execution.assign" || op == "task.cancel" || op == "task.plan" || op == "task.owner" || op == "task.tag" {
			return az.ErrForbidden
		}
		// Execution commands recheck explicit assignment and instance/generation in
		// their own domain. Read access still requires task participation or
		// membership for writes. Additional collaboration grants are read-only.
		ok, e := s.d.Store.HasParticipant(ctx, az.Participant{Tenant: p.Tenant, TaskID: t.ID, Subject: p.ID})
		if e != nil {
			return e
		}
		if ok {
			return nil
		}
		var project *catalog.Project
		if t.ProjectID != "" {
			v, e := s.d.Projects.GetProject(ctx, p.Tenant, t.ProjectID)
			if e != nil && !errors.Is(e, fault.ErrNotFound) {
				return e
			}
			if e == nil {
				project = &v
			}
		}
		if project != nil && project.Includes(p.ID) {
			return nil
		}
		if op == "task.read" {
			if project != nil {
				ok, err := s.d.Store.HandlesProject(ctx, p.Tenant, t.ProjectID, p.ID)
				if err != nil || ok {
					return err
				}
			}
			if p.Kind == "agent" && p.OwnerID != "" {
				return s.ownerRead(ctx, p, t, project)
			}
		}
		// A person acts for their own Agents: what a participant may do, on a
		// task one of their active Agents may read. Execution stays with the
		// handler, so a person takes the work over by reassigning it.
		if op == "task.read" || op == "commit.append" || op == "file.upload" {
			ok, e := s.agentReads(ctx, p, t, project)
			if e != nil {
				return e
			}
			if ok {
				return nil
			}
		}
		return az.ErrForbidden
	default:
		return az.ErrForbidden
	}
}

// mayReassign: the handler and the assigner must still take part in the task
// (a write never outruns read access); the project owner reads it through the
// project.
func (s *Service) mayReassign(ctx context.Context, p identity.Principal, t task.Task) (bool, error) {
	assigned, err := s.d.Store.IsAssigned(ctx, p.Tenant, t.ID, p.ID)
	if err != nil {
		return false, err
	}
	by := ""
	if !assigned {
		if by, err = s.d.Store.AssignedBy(ctx, p.Tenant, t.ID); err != nil {
			return false, err
		}
	}
	if assigned || (by != "" && by == p.ID) {
		participating, err := s.d.Store.HasParticipant(ctx, az.Participant{Tenant: p.Tenant, TaskID: t.ID, Subject: p.ID})
		if err != nil || participating {
			return participating, err
		}
	}
	if t.ProjectID != "" && p.Kind == "human" {
		project, err := s.d.Projects.GetProject(ctx, p.Tenant, t.ProjectID)
		if err != nil && !errors.Is(err, fault.ErrNotFound) {
			return false, err
		}
		if err == nil && project.Owner == p.ID {
			return true, nil
		}
	}
	// The owner of the handling Agent may hand its work on, to themself too.
	return s.agentHandles(ctx, p, t)
}

// agentReads reports whether one of p's active Agents may read t: as a
// participant, or through the task's project (already read by the caller).
// Only a person acts for Agents; a
// deactivated Agent grants nothing.
func (s *Service) agentReads(ctx context.Context, p identity.Principal, t task.Task, project *catalog.Project) (bool, error) {
	if p.Kind != "human" {
		return false, nil
	}
	in, err := s.d.Store.AgentParticipants(ctx, p.Tenant, t.ID, p.ID)
	if err != nil || len(in) > 0 {
		return len(in) > 0, err
	}
	if project == nil {
		return false, nil
	}
	agents, err := s.d.Store.AgentsOf(ctx, p.Tenant, p.ID)
	if err != nil {
		return false, err
	}
	for _, a := range agents {
		if project.Includes(a.Subject) {
			return true, nil
		}
	}
	return false, nil
}

// agentHandles reports whether one of p's active Agents is t's current
// handler and still takes part in it, as the Agent itself must to hand on.
func (s *Service) agentHandles(ctx context.Context, p identity.Principal, t task.Task) (bool, error) {
	if p.Kind != "human" {
		return false, nil
	}
	in, err := s.d.Store.AgentParticipants(ctx, p.Tenant, t.ID, p.ID)
	if err != nil {
		return false, err
	}
	for _, a := range in {
		if assigned, err := s.d.Store.IsAssigned(ctx, p.Tenant, t.ID, a); err != nil || assigned {
			return assigned, err
		}
	}
	return false, nil
}

// ownsAgent allows a person to manage an Agent they own, or an administrator
// any Agent of the tenant. Profile edits by non-owners are limited to public Agents.
// An unknown or non-Agent target is forbidden, so the
// answer does not reveal whether a subject exists.
func (s *Service) ownsAgent(ctx context.Context, p identity.Principal, admin bool, subject string, profileOnly bool) error {
	if p.Kind != "human" {
		return az.ErrForbidden
	}
	target, err := s.d.Principals.Resolve(ctx, p.Tenant, subject)
	if errors.Is(err, fault.ErrNotFound) {
		return az.ErrForbidden
	}
	if err != nil {
		return err
	}
	if target.Kind == "agent" && (target.OwnerID == p.ID || (admin && (!profileOnly || target.OwnerID == ""))) {
		return nil
	}
	return az.ErrForbidden
}

// ownerRead deliberately bypasses administrator privileges and never recurses.
func (s *Service) ownerRead(ctx context.Context, p identity.Principal, t task.Task, project *catalog.Project) error {
	owner, err := s.d.Principals.Resolve(ctx, p.Tenant, p.OwnerID)
	if errors.Is(err, fault.ErrNotFound) {
		return az.ErrForbidden
	}
	if err != nil {
		return err
	}
	if owner.Kind != "human" {
		return az.ErrForbidden
	}
	if err = s.Check(ctx, owner, az.OpTenantMember, p.Tenant); err != nil {
		return err
	}
	if t.Owner == owner.ID || project != nil && project.Includes(owner.ID) {
		return nil
	}
	ok, err := s.d.Store.HasParticipant(ctx, az.Participant{Tenant: p.Tenant, TaskID: t.ID, Subject: owner.ID})
	if err != nil || ok {
		return err
	}
	if project != nil {
		ok, err = s.d.Store.HandlesProject(ctx, p.Tenant, t.ProjectID, owner.ID)
		if err != nil || ok {
			return err
		}
	}
	ok, err = s.agentReads(ctx, owner, t, project)
	if err != nil || ok {
		return err
	}
	agents, err := s.d.Store.AgentsOf(ctx, p.Tenant, owner.ID)
	if err != nil {
		return err
	}
	for _, a := range agents {
		if a.Subject == t.Owner {
			return nil
		}
	}
	return az.ErrForbidden
}

// wake checks trusted origin only. Task facts independently select the next actor.
func (s *Service) wake(ctx context.Context, p identity.Principal, t task.Task) error {
	if p.Kind != "agent" || p.OwnerID == "" {
		return nil
	}
	owner, err := s.d.Principals.Resolve(ctx, p.Tenant, p.OwnerID)
	if errors.Is(err, fault.ErrNotFound) {
		return az.ErrForbidden
	}
	if err != nil {
		return err
	}
	if owner.Kind != "human" {
		return az.ErrForbidden
	}
	if err = s.Check(ctx, owner, az.OpTenantMember, p.Tenant); err != nil {
		return err
	}
	if t.Owner == owner.ID || t.Owner == p.ID {
		return nil
	}
	agents, err := s.d.Store.AgentsOf(ctx, p.Tenant, owner.ID)
	if err != nil {
		return err
	}
	for _, a := range agents {
		if a.Subject == t.Owner {
			return nil
		}
	}
	by, err := s.d.Store.AssignedBy(ctx, p.Tenant, t.ID)
	if err != nil && !errors.Is(err, fault.ErrNotFound) {
		return err
	}
	if by == owner.ID {
		ok, err := s.d.Store.IsAssigned(ctx, p.Tenant, t.ID, p.ID)
		if err != nil || ok {
			return err
		}
	}
	if t.ProjectID != "" {
		project, err := s.d.Projects.GetProject(ctx, p.Tenant, t.ProjectID)
		if err != nil && !errors.Is(err, fault.ErrNotFound) {
			return err
		}
		if err == nil && project.Owner == owner.ID {
			return nil
		}
	}
	return az.ErrForbidden
}
