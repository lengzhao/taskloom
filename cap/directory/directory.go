// Package directory reads who the caller is and who else is in the tenant:
// the session's viewer, the active member directory any member picks people
// from, and the administrators' full member list. It writes nothing.
package directory

import (
	"context"

	"github.com/lengzhao/taskloom/cap/authorization"
)

type Viewer struct {
	LarkOwnerMention   bool
	LarkMentionVersion int64
	*authorization.AgentPrompt
	Tenant, Subject, Name, Kind string
	CanAdmin                    bool
}

// PeoplePage is one page of the member directory; Next, when set, is the
// After of the following page.
type PeoplePage struct {
	Items []authorization.MemberOption
	Next  string `json:",omitempty"`
}

// Directory page sizes: Limit 0 means PeopleDefault, larger values are capped.
const (
	PeopleDefault = 50
	PeopleMax     = 200
)

type Queries interface {
	AgentPrompt(ctx context.Context, credential, subject string) (authorization.AgentPrompt, error)
	Viewer(ctx context.Context, credential string) (Viewer, error)
	// Members is the administrators' list, inactive members included.
	Members(ctx context.Context, credential string) ([]authorization.DirectoryMember, error)
	// People pages the active member directory, readable by any active member,
	// Agents included: it is where an addressee or assignee is picked.
	People(ctx context.Context, credential string, q authorization.MemberQuery) (PeoplePage, error)
	// OwnAgents lists the caller's own Agents, inactive ones included. Only an
	// active human member may ask.
	OwnAgents(ctx context.Context, credential string) ([]authorization.DirectoryMember, error)
}
