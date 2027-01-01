// Package directory reads the caller's own identity and the tenant's member
// directory; it writes nothing.
package directory

import (
	"context"
	"errors"

	"github.com/lengzhao/pluginkit"
	az "github.com/lengzhao/taskloom/cap/authorization"
	api "github.com/lengzhao/taskloom/cap/directory"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/unitofwork"
)

type Deps struct {
	Transactions  unitofwork.Viewer      `json:"transactions"`
	Identity      identity.Authenticator `json:"identity"`
	Authorization az.Authorizer          `json:"authorization"`
	Members       az.MemberDirectory     `json:"members"`
}

type Config struct {
	// AgentDescriptions is indexed by tenant then subject, never by display name.
	AgentDescriptions map[string]map[string]string `json:"agentDescriptions"`
}
type Module struct {
	d Deps
	c Config
}

func init() { pluginkit.Register("query/directory", New) }

func New(c Config, d Deps) (*Module, error) {
	if d.Transactions == nil || d.Identity == nil || d.Authorization == nil || d.Members == nil {
		return nil, errors.New("directory capabilities required")
	}
	for tenant, agents := range c.AgentDescriptions {
		for subject, description := range agents {
			if tenant == "" || subject == "" || len([]rune(description)) > 500 {
				return nil, errors.New("agentDescriptions requires tenant, subject and at most 500 characters")
			}
		}
	}
	return &Module{d, c}, nil
}

// actor is an authenticated, active member of their tenant.
func (m *Module) actor(ctx context.Context, token string) (identity.Principal, error) {
	p, e := m.d.Identity.Authenticate(ctx, token)
	if e != nil {
		return p, e
	}
	member, e := m.d.Members.GetMember(ctx, p.Tenant, p.ID)
	if e != nil || !member.Active || (member.Role != "admin" && member.Role != "member") {
		return p, az.ErrForbidden
	}
	return p, nil
}

// People pages the tenant's active members (subject, kind, owner) for any
// active member, Agents included: it is the one selector for addressees,
// assignees, participants and project owners. It exposes no credentials.
func (m *Module) People(ctx context.Context, token string, q az.MemberQuery) (api.PeoplePage, error) {
	out := api.PeoplePage{Items: []az.MemberOption{}}
	if q.Kind != "" && q.Kind != "human" && q.Kind != "agent" {
		return out, fault.Input(fault.CodeInvalid, "kind")
	}
	switch {
	case q.Limit <= 0:
		q.Limit = api.PeopleDefault
	case q.Limit > api.PeopleMax:
		q.Limit = api.PeopleMax
	}
	size := q.Limit
	q.Limit++ // one extra row tells whether another page follows
	e := m.d.Transactions.View(ctx, func(tx context.Context) error {
		p, e := m.actor(tx, token)
		if e != nil {
			return e
		}
		items, e := m.d.Members.ListActiveMembers(tx, p.Tenant, q)
		if e != nil {
			return e
		}
		if len(items) > size {
			items = items[:size]
			out.Next = items[size-1].Subject
		}
		for i := range items {
			if items[i].Kind == "agent" && items[i].DescriptionVersion == 0 {
				items[i].Description = m.c.AgentDescriptions[p.Tenant][items[i].Subject]
			}
		}
		out.Items = items
		return nil
	})
	return out, e
}

func (m *Module) Viewer(ctx context.Context, token string) (api.Viewer, error) {
	var out api.Viewer
	e := m.d.Transactions.View(ctx, func(tx context.Context) error {
		p, e := m.d.Identity.Authenticate(tx, token)
		if e != nil {
			return e
		}
		member, e := m.d.Members.GetMember(tx, p.Tenant, p.ID)
		if e != nil || !member.Active {
			return az.ErrForbidden
		}
		self, e := m.d.Members.ListActiveMembers(tx, p.Tenant, az.MemberQuery{Subject: p.ID})
		if e != nil {
			return e
		}
		if len(self) != 1 {
			return az.ErrForbidden
		}
		out = api.Viewer{Tenant: p.Tenant, Subject: p.ID, Name: self[0].Name, Kind: p.Kind, CanAdmin: m.d.Authorization.Check(tx, p, "member.set", p.Tenant) == nil}
		out.LarkOwnerMention, out.LarkMentionVersion = !self[0].LarkOwnerMuted, self[0].LarkMentionVersion
		if p.Kind == "agent" {
			role, err := m.d.Members.AgentPrompt(tx, p.Tenant, p.ID)
			if err != nil {
				return err
			}
			out.AgentPrompt = &role
		}
		return nil
	})
	return out, e
}

func (m *Module) Members(ctx context.Context, token string) ([]az.DirectoryMember, error) {
	out := []az.DirectoryMember{}
	e := m.d.Transactions.View(ctx, func(tx context.Context) error {
		p, e := m.d.Identity.Authenticate(tx, token)
		if e != nil {
			return e
		}
		if e = m.d.Authorization.Check(tx, p, "member.set", p.Tenant); e != nil {
			return e
		}
		out, e = m.d.Members.ListMembers(tx, p.Tenant)
		return e
	})
	return out, e
}

// OwnAgents lists the caller's own Agents, stopped ones included. Agents may
// not manage Agents, so only an active human member passes.
func (m *Module) OwnAgents(ctx context.Context, token string) ([]az.DirectoryMember, error) {
	out := []az.DirectoryMember{}
	e := m.d.Transactions.View(ctx, func(tx context.Context) error {
		p, e := m.actor(tx, token)
		if e != nil {
			return e
		}
		if p.Kind != "human" {
			return az.ErrForbidden
		}
		out, e = m.d.Members.ListOwnedAgents(tx, p.Tenant, p.ID)
		return e
	})
	return out, e
}

func (m *Module) AgentPrompt(ctx context.Context, token, subject string) (out az.AgentPrompt, err error) {
	err = m.d.Transactions.View(ctx, func(tx context.Context) error {
		p, e := m.d.Identity.Authenticate(tx, token)
		if e != nil {
			return e
		}
		if e = m.d.Authorization.Check(tx, p, "agent.prompt", subject); e != nil {
			return e
		}
		out, e = m.d.Members.AgentPrompt(tx, p.Tenant, subject)
		return e
	})
	return
}
