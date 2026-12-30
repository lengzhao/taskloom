package workspace

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/lengzhao/taskloom/cap/security"
	"net/http"
	"strings"
	"time"

	"github.com/lengzhao/taskloom/runtime/httpx"
)

// agents serves owner self-service. The owner is always the authenticated caller;
// the client never names an owner or an Agent ID on create.
func (m *Module) agents(w http.ResponseWriter, r *http.Request, token string) (any, error) {
	ctx := r.Context()
	key := r.Header.Get("Idempotency-Key")
	path := r.URL.Path
	if strings.HasSuffix(path, "/agents/overview") {
		hosts, err := m.runtimeCatalog(w, r, token)
		if err != nil {
			return nil, err
		}
		agents, err := m.d.Queries.OwnAgents(ctx, token)
		if err != nil {
			return nil, err
		}
		data := map[string]any{"Agents": agents, "Hosts": hosts}
		raw, err := json.Marshal(data)
		if err != nil {
			return nil, err
		}
		tag := fmt.Sprintf(`"%x"`, sha256.Sum256(raw))
		w.Header().Set("ETag", tag)
		if r.Header.Get("If-None-Match") == tag {
			w.WriteHeader(http.StatusNotModified)
			return nil, errDecoded
		}
		return data, nil
	}
	if strings.HasSuffix(path, "/agents/runtimes") || strings.HasSuffix(path, "/agents/runtimes/inspect-model") {
		return m.runtimeCatalog(w, r, token)
	}
	if strings.HasSuffix(path, "/agents/preview") {
		if _, e := m.d.Queries.OwnAgents(ctx, token); e != nil {
			return nil, e
		}
		var in struct{ YAML string }
		if !httpx.Decode(w, r, &in) {
			return nil, errDecoded
		}
		w.Header().Set("Cache-Control", "no-store")
		return parseProfile(in.YAML)
	}
	if strings.HasSuffix(path, "/agents") {
		if r.Method == http.MethodGet {
			return m.d.Queries.OwnAgents(ctx, token)
		}
		var in security.AgentProfile
		if !httpx.Decode(w, r, &in) {
			return nil, errDecoded
		}
		view, e := m.d.Queries.Viewer(ctx, token)
		if e != nil {
			return nil, e
		}
		subject, e := m.d.Security.CreateOwnAgentProfile(ctx, token, key, view.Subject, in)
		if e != nil {
			return nil, e
		}
		return map[string]string{"Subject": subject}, nil
	}
	id := r.PathValue("id")
	switch {
	case strings.HasSuffix(path, "/sessions"), r.PathValue("session") != "":
		var in struct{}
		if !httpx.Decode(w, r, &in) {
			return nil, errDecoded
		}
		if sid := r.PathValue("session"); sid != "" {
			out, err := m.d.Security.RenewAgentSession(ctx, token, key, id, sid)
			return map[string]any{"ExpiresAt": out.ExpiresAt}, err
		}
		return m.d.Security.OpenAgentSession(ctx, token, key, id)
	case strings.HasSuffix(path, "/credentials/revoke"):
		var in struct{}
		if !httpx.Decode(w, r, &in) {
			return nil, errDecoded
		}
		e := m.d.Security.RevokeOwnAgent(ctx, token, key, id)
		return map[string]bool{"ok": e == nil}, e
	case strings.HasSuffix(path, "/credentials"):
		var in struct{ ExpiresAt time.Time }
		if !httpx.Decode(w, r, &in) {
			return nil, errDecoded
		}
		return m.d.Security.IssueOwnAgent(ctx, token, key, id, in.ExpiresAt)
	case strings.HasSuffix(path, "/active"):
		var in struct{ Active bool }
		if !httpx.Decode(w, r, &in) {
			return nil, errDecoded
		}
		e := m.d.Security.SetOwnAgentActive(ctx, token, key, id, in.Active)
		return map[string]bool{"ok": e == nil}, e
	default: // /rename
		var in struct{ Name string }
		if !httpx.Decode(w, r, &in) {
			return nil, errDecoded
		}
		e := m.d.Security.RenameOwnAgent(ctx, token, key, id, in.Name)
		return map[string]bool{"ok": e == nil}, e
	}
}
