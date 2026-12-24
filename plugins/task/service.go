// Package task implements the commands on a task's own facts (see cap/taskcommand).
package task

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"

	"github.com/lengzhao/pluginkit"
	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/catalog"
	capcommand "github.com/lengzhao/taskloom/cap/command"
	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/flowfacts"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/record"
	"github.com/lengzhao/taskloom/cap/task"
	"github.com/lengzhao/taskloom/cap/taskwait"
)

type ParticipantStore interface {
	az.ParticipantWriter
	HasParticipant(context.Context, az.Participant) (bool, error)
}

// WaitStore checks the graph and the current handler in the same serialized command.
type WaitStore interface {
	taskwait.Store
	Assignee(context.Context, string, string) (string, error)
	WaitChildren(context.Context, string, []string) ([]string, error)
	WaitPhases(context.Context, string, []string) (map[string]flow.Phase, error)
	WaitTargets(context.Context, string, []string) (map[string][]string, error)
}
type Deps struct {
	Waits WaitStore `json:"waits"`
	// Catalog says where a task may be filed and which tags it may carry.
	Catalog       catalog.Reader         `json:"catalog"`
	Tasks         task.Store             `json:"tasks"`
	Commits       commit.Log             `json:"commits"`
	Flow          TaskFlow               `json:"flow"`
	Identity      identity.Authenticator `json:"identity"`
	Authorization az.Authorizer          `json:"authorization"`
	Commands      capcommand.Handler     `json:"commands"`
	Members       az.MemberDirectory     `json:"members"`
	Participants  ParticipantStore       `json:"participants"`
	Events        record.EventWriter     `json:"events"`
	// Comments and creation of subtasks count as execution progress.
	Executor execution.Executor `json:"executor"`
	// Creation checks membership, project, execution and access, then writes the
	// task, timeline, assignment and events atomically. Assignment stays in execution.
	Assigner execution.Assigner `json:"assigner"`
}

// Agent assignment policies: whom an Agent may assign a subtask it creates to.
const (
	AgentAssignAny  = "any"  // any active member, person or Agent
	AgentAssignSelf = "self" // only the creating Agent
	AgentAssignNone = "none" // nobody; the subtask's owner assigns it
)

type Config struct {
	// AgentAssign limits initial assignment by the creating Agent, including deferred assignment.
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
	if d.Waits == nil || d.Catalog == nil || d.Tasks == nil || d.Commits == nil || d.Flow == nil || d.Members == nil || d.Participants == nil || d.Identity == nil || d.Authorization == nil || d.Events == nil || d.Executor == nil || d.Assigner == nil {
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

// appendCommit fills in the commit's task, author, then appends it.
func (s *Service) appendCommit(ctx context.Context, p identity.Principal, t task.Task, c commit.Commit) (commit.Commit, error) {
	c.Tenant, c.TaskID, c.ID, c.Author, c.OwnerID = p.Tenant, t.ID, id(), p.ID, p.OwnerID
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
	ReadFacts(context.Context, task.Task, bool) (flowfacts.Snapshot, error)
	Read(context.Context, task.Task) (flow.Position, error)
	flow.Initializer
	flow.Refresher
	CheckSplit(ctx context.Context, t task.Task) error
}
