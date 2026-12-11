package workspace

import (
	"net/http"
	"strings"
	"time"

	"github.com/lengzhao/taskloom/runtime/httpx"
)

// ownCredential serves a person's own personal credential. The subject is
// always the authenticated caller; the client never names one.
func (m *Module) ownCredential(w http.ResponseWriter, r *http.Request, token string) (any, error) {
	ctx := r.Context()
	key := r.Header.Get("Idempotency-Key")
	revoke := strings.HasSuffix(r.URL.Path, "/revoke")
	var expires struct{ ExpiresAt time.Time }
	if revoke {
		var in struct{}
		if !httpx.Decode(w, r, &in) {
			return nil, errDecoded
		}
	} else if !httpx.Decode(w, r, &expires) {
		return nil, errDecoded
	}
	p, e := m.d.Identity.Authenticate(ctx, token)
	if e != nil {
		return nil, e
	}
	if revoke {
		e = m.d.Security.RevokeOwnCredential(ctx, token, key, p.ID)
		return map[string]bool{"ok": e == nil}, e
	}
	return m.d.Security.IssueOwnCredential(ctx, token, key, p.ID, expires.ExpiresAt)
}
