// Package task implements the commands on a task's own facts (see cap/taskcommand).
package task

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"

	"github.com/lengzhao/taskloom/cap/catalog"
	capcommand "github.com/lengzhao/taskloom/cap/command"

	"github.com/lengzhao/pluginkit"
	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/plan"
	"github.com/lengzhao/taskloom/cap/record"
	"github.com/lengzhao/taskloom/cap/task"
)

type Deps struct {
	// Catalog says where a task may be filed and which tags it may carry.
	Catalog       catalog.Reader         `json:"catalog"`
	Tasks         task.Store             `json:"tasks"`
	Commits       commit.Log             `json:"commits"`
	Flow          TaskFlow               `json:"flow"`
	Identity      identity.Authenticator `json:"identity"`
	Authorization az.Authorizer          `json:"authorization"`
	Commands      capcommand.Handler     `json:"commands"`
	Members       az.MemberDirectory     `json:"members"`
	Participants  az.ParticipantWriter   `json:"participants"`
	Events        record.EventWriter     `json:"events"`
	// Executor is the caller's own execution of a task: an Agent's comment
	// counts as progress on it, and an Agent splitting the task it executes
	// keeps it across the basis change it made.
	Executor execution.Executor `json:"executor"`
	// Placer places a task created under a parent in the same transaction.
	Placer plan.Placer `json:"placer"`
	// Assigner assigns a task created in the same transaction, and restarts
	// a person's work when Edit changes the basis.
	// Thirteen fields, reviewed: every one is a capability a task command
	// writes or checks in its own transaction. Placement and assignment rules
	// stay in the plan and execution modules; Placer and Assigner only let
	// creation, placing and assigning, or a basis edit and the handler's
	// restart, be one atomic command.
	Assigner execution.Assigner `json:"assigner"`
}

// Agent assignment policies: whom an Agent may assign a subtask it creates to.
const (
	AgentAssignAny  = "any"  // any active member, person or Agent
	AgentAssignSelf = "self" // only the creating Agent
	AgentAssignNone = "none" // nobody; the subtask's owner assigns it
)

type Config struct {
	// AgentAssign limits the Assignee an Agent may name when it creates a
	// subtask: any (default), self or none. It constrains later creations only.
	AgentAssign string `json:"agentAssign"`
}

func (c *Config) SetDefaults() {
	if c.AgentAssign == "" {
		c.AgentAssign = AgentAssignAny
	}
}
func (c *Config) Validate() error {
	switch c.AgentAssign {
	case AgentAssignAny, AgentAssignSelf, AgentAssignNone:
		return nil
	}
	return fmt.Errorf("unknown agentAssign %q", c.AgentAssign)
}

type Service struct {
	c Config
	d Deps
}

func init() {
	pluginkit.Register("commands/task", NewWithConfig)
}

// New builds the service with the default configuration.
func New(d Deps) (*Service, error) { return NewWithConfig(Config{}, d) }
func NewWithConfig(c Config, d Deps) (*Service, error) {
	c.SetDefaults()
	if e := c.Validate(); e != nil {
		return nil, e
	}
	if d.Catalog == nil || d.Tasks == nil || d.Commits == nil || d.Flow == nil || d.Members == nil || d.Participants == nil || d.Identity == nil || d.Authorization == nil || d.Events == nil || d.Executor == nil || d.Placer == nil || d.Assigner == nil {
		return nil, errors.New("task capabilities required")
	}
	if d.Commands == nil {
		return nil, errors.New("command lifecycle required")
	}
	return &Service{c: c, d: d}, nil
}
func id() string {
	var b [16]byte
	if _, e := rand.Read(b[:]); e != nil {
		panic("entropy unavailable")
	}
	return fmt.Sprintf("%x", b)
}

func (s *Service) allowed(ctx context.Context, p identity.Principal, action, id string) bool {
	return s.d.Authorization.Check(ctx, p, action, id) == nil
}
func (s *Service) append(ctx context.Context, p identity.Principal, t task.Task, kind, body, ref string) (commit.Commit, error) {
	return s.appendCommit(ctx, p, t, commit.Commit{Kind: kind, Body: body, RefID: ref})
}

// appendCommit fills in the commit's task, author and basis, then appends it.
func (s *Service) appendCommit(ctx context.Context, p identity.Principal, t task.Task, c commit.Commit) (commit.Commit, error) {
	c.Tenant, c.TaskID, c.ID, c.Author, c.OwnerID, c.BasisVersion = p.Tenant, t.ID, id(), p.ID, p.OwnerID, t.BasisVersion
	if e := s.d.Commits.Append(ctx, c); e != nil {
		return c, e
	}
	return s.d.Commits.Get(ctx, p.Tenant, t.ID, c.ID)
}
func (s *Service) event(ctx context.Context, t task.Task) error {
	return s.d.Events.AppendEvent(ctx, record.Event{Tenant: t.Tenant, Resource: t.ID, Kind: record.EventTaskChanged})
}
func (s *Service) actor(ctx context.Context, token string) (identity.Principal, error) {
	p, e := s.d.Identity.Authenticate(ctx, token)
	if e != nil {
		return p, e
	}
	m, e := s.d.Members.GetMember(ctx, p.Tenant, p.ID)
	if e != nil || !m.Active || (m.Role != "admin" && m.Role != "member") {
		return p, az.ErrForbidden
	}
	return p, nil
}

// TaskFlow limits flow access to the operations used here.
type TaskFlow interface {
	flow.Reader
	flow.Initializer
	flow.Refresher
}
