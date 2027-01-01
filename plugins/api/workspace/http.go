package workspace

import (
	"errors"
	"github.com/lengzhao/taskloom/runtime/httpx"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/lengzhao/pluginkit"
	"github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/catalog"
	"github.com/lengzhao/taskloom/cap/changes"
	"github.com/lengzhao/taskloom/cap/directory"
	"github.com/lengzhao/taskloom/cap/httpapi"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/security"
)

// Origin and CSRF checks belong to the HTTP transport; this module only needs
// the tenant to log into when one database holds several.
type Config struct {
	LoginTenant string `json:"loginTenant"`
}

// Tasks have their own adapters (api/task, api/work); this module serves
// the session, the space and its projects, the member directory, the change
// feed and administration.
type Deps struct {
	Catalog  catalog.Service         `json:"catalog"`
	Queries  directory.Queries       `json:"queries"`
	Changes  changes.Feed            `json:"changes"`
	Identity identity.Authenticator  `json:"identity"`
	Security security.Administration `json:"security"`
}
type Module struct {
	c             Config
	d             Deps
	mu            sync.Mutex
	loginAttempts map[string]loginWindow
	runtimes      runtimeCache
}

func init() { pluginkit.Register("api/workspace", New) }
func New(c Config, d Deps) (*Module, error) {
	if d.Catalog == nil || d.Queries == nil || d.Changes == nil || d.Identity == nil || d.Security == nil {
		return nil, errors.New("workspace capabilities required")
	}
	return &Module{c: c, d: d, loginAttempts: map[string]loginWindow{}}, nil
}
func (m *Module) Routes() []httpapi.Route {
	routes := []httpapi.Route{}
	for _, r := range []struct{ method, path, op string }{
		{"GET", "/app", "ui.app"}, {"GET", "/connect.sh", "ui.connect-script"}, {"POST", "/session", "session.login"}, {"DELETE", "/session", "session.logout"},
		{"GET", "/me", "session.viewer"}, {"POST", "/account/password", "identity.password.change"},
		{"POST", "/account/description", "member.describe"},
		{"POST", "/account/lark-mention", "account.lark-mention"},
		{"POST", "/account/runtime", "agent.runtime"}, {"POST", "/account/runtime-report", "agent.runtime.report"},
		{"GET", "/account/prompt", "agent.prompt.read"}, {"POST", "/account/prompt", "agent.prompt"},
		{"POST", "/account/profile", "identity.rename.self"},
		{"POST", "/account/credential", "credential.self.issue"}, {"POST", "/account/credential/revoke", "credential.self.revoke"},
		{"GET", "/space", "space.read"}, {"PATCH", "/space", "space.edit"},
		{"GET", "/projects", "projects.list"}, {"POST", "/projects", "project.create"}, {"PATCH", "/projects/{id}", "project.edit"},
		{"GET", "/tags", "tags.list"}, {"POST", "/tags", "tag.create"}, {"PATCH", "/tags/{id}", "tag.edit"},
		{"GET", "/tags/recommended", "tags.recommended"}, {"POST", "/tags/recommended", "tag.import"},
		{"GET", "/people", "people.list"}, {"GET", "/changes", "changes.read"}, {"GET", "/changes/ws", "changes.stream"},
		{"GET", "/admin/members", "members.list"}, {"POST", "/admin/members", "members.set"},
		{"POST", "/admin/identities", "identity.create"}, {"POST", "/admin/identities/rename", "identity.rename"},
		{"POST", "/admin/users/password", "identity.password"},
		{"GET", "/agents/overview", "agent.overview"}, {"GET", "/agents/runtimes", "agent.runtimes"}, {"POST", "/agents/runtimes", "agent.runtimes.publish"},
		{"POST", "/agents/runtimes/inspect-model", "agent.runtimes.inspect"},
		{"POST", "/agents/preview", "agent.profile.preview"}, {"GET", "/agents", "agents.list"}, {"POST", "/agents", "agent.create"},
		{"POST", "/agents/{id}/sessions", "agent.session.open"}, {"POST", "/agents/{id}/sessions/{session}/renew", "agent.session.renew"},
		{"POST", "/agents/{id}/credentials", "agent.issue"}, {"POST", "/agents/{id}/credentials/revoke", "agent.revoke"},
		{"POST", "/agents/{id}/active", "agent.activate"}, {"POST", "/agents/{id}/rename", "agent.rename"},
		{"POST", "/admin/credentials", "identity.issue"}, {"POST", "/admin/credentials/revoke", "identity.revoke"},
	} {
		routes = append(routes, httpapi.Route{Method: r.method, Path: r.path, Operation: r.op, Handler: http.HandlerFunc(m.serve)})
	}
	return routes
}

func (m *Module) serve(w http.ResponseWriter, r *http.Request) {
	token := httpx.Credential(r)
	path := r.URL.Path
	if strings.HasSuffix(path, "/connect.sh") {
		serveConnectScript(w, r)
		return
	}
	if strings.HasSuffix(path, "/app") {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(page)
		return
	}
	if strings.HasSuffix(path, "/session") {
		m.session(w, r)
		return
	}
	ctx := r.Context()
	key := r.Header.Get("Idempotency-Key")
	var result any
	var err error
	switch {
	// First: Agent IDs are free-form, so "/agents/projects-bot/rename" must not
	// match the "/projects" or "/credentials" cases below.
	case strings.HasSuffix(path, "/agents"), strings.Contains(path, "/agents/"):
		result, err = m.agents(w, r, token)
		if err == errDecoded {
			return
		}
	// Before the administration case: "/account/credential" must not be taken
	// for the administrator's "/credentials".
	case strings.HasSuffix(path, "/account/credential"), strings.HasSuffix(path, "/account/credential/revoke"):
		result, err = m.ownCredential(w, r, token)
		if err == errDecoded {
			return
		}
	case strings.HasSuffix(path, "/space"):
		if r.Method == "GET" {
			result, err = m.d.Catalog.Space(ctx, token)
		} else {
			var in catalog.SpaceEdit
			if !httpx.Decode(w, r, &in) {
				return
			}
			if err = m.d.Catalog.EditSpace(ctx, token, key, in); err == nil {
				result, err = m.d.Catalog.Space(ctx, token)
			}
		}
	case strings.HasSuffix(path, "/people"):
		q := r.URL.Query()
		limit, _ := strconv.Atoi(q.Get("limit"))
		result, err = m.d.Queries.People(ctx, token, authorization.MemberQuery{Search: q.Get("q"), Kind: q.Get("kind"), After: q.Get("after"), Limit: limit})
	case strings.Contains(path, "/projects"):
		if r.Method == "GET" {
			result, err = m.d.Catalog.Projects(ctx, token)
		} else {
			var in catalog.ProjectEdit
			if !httpx.Decode(w, r, &in) {
				return
			}
			in.ID = r.PathValue("id")
			var id string
			if id, err = m.d.Catalog.SaveProject(ctx, token, key, in); err == nil {
				result, err = m.d.Catalog.Project(ctx, token, id)
			}
		}
	case strings.HasSuffix(path, "/tags/recommended"):
		if r.Method == "GET" {
			result, err = m.d.Catalog.RecommendedTags(ctx, token)
		} else if _, err = m.d.Catalog.ImportRecommendedTags(ctx, token, key); err == nil {
			result, err = m.d.Catalog.Tags(ctx, token)
		}
	case strings.Contains(path, "/tags"):
		if r.Method == "GET" {
			result, err = m.d.Catalog.Tags(ctx, token)
		} else {
			var in catalog.TagEdit
			if !httpx.Decode(w, r, &in) {
				return
			}
			in.ID = r.PathValue("id")
			var id string
			if id, err = m.d.Catalog.SaveTag(ctx, token, key, in); err == nil {
				result, err = m.d.Catalog.Tag(ctx, token, id)
			}
		}
	case strings.HasSuffix(path, "/account/prompt") && r.Method == "GET":
		w.Header().Set("Cache-Control", "no-store")
		result, err = m.d.Queries.AgentPrompt(ctx, token, r.URL.Query().Get("subject"))
	case strings.HasSuffix(path, "/me"):
		w.Header().Set("Cache-Control", "no-store")
		result, err = m.d.Queries.Viewer(ctx, token)
	case strings.HasSuffix(path, "/members") && r.Method == "GET":
		result, err = m.d.Queries.Members(ctx, token)
	case strings.HasSuffix(path, "/account/lark-mention"), strings.HasSuffix(path, "/account/runtime"), strings.HasSuffix(path, "/account/runtime-report"), strings.HasSuffix(path, "/password"), strings.HasSuffix(path, "/account/prompt"), strings.HasSuffix(path, "/identities"), strings.HasSuffix(path, "/account/description"), strings.HasSuffix(path, "/account/profile"), strings.HasSuffix(path, "/identities/rename"), strings.HasSuffix(path, "/credentials"), strings.HasSuffix(path, "/credentials/revoke"):
		result, err = m.administration(w, r, token)
		if err == errDecoded {
			return
		}
	case strings.HasSuffix(path, "/changes/ws"):
		m.streamChanges(w, r, token)
		return
	case strings.HasSuffix(path, "/changes"):
		result, err = m.d.Changes.Changes(ctx, token, r.URL.Query().Get("cursor"))
	case strings.HasSuffix(path, "/members"):
		// The tenant comes from authentication, never from the request.
		var in struct {
			Subject, Role string
			Active        bool
		}
		if !httpx.Decode(w, r, &in) {
			return
		}
		var viewer directory.Viewer
		if viewer, err = m.d.Queries.Viewer(ctx, token); err == nil {
			err = m.d.Security.SetMember(ctx, token, key, authorization.Member{Tenant: viewer.Tenant, Subject: in.Subject, Role: in.Role, Active: in.Active})
		}
		result = map[string]bool{"ok": err == nil}
	}
	if err != nil {
		httpx.Fail(w, err)
		return
	}
	httpx.Write(w, result)
}
