package workspace

import (
	"errors"
	"net/http"
	"strings"
	"time"

	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/security"
	"github.com/lengzhao/taskloom/runtime/httpx"
)

// Decode already writes the protocol error. Keep it separate from domain failures.
var errDecoded = errors.New("response already written")

// Tenant comes from authentication; browser DTOs cannot choose a tenant or role.
func (m *Module) administration(w http.ResponseWriter, r *http.Request, token string) (any, error) {
	ctx := r.Context()
	p, e := m.d.Identity.Authenticate(ctx, token)
	if e != nil {
		return nil, e
	}
	key := r.Header.Get("Idempotency-Key")
	if strings.HasSuffix(r.URL.Path, "/account/lark-mention") {
		var in struct {
			LarkOwnerMention   *bool
			LarkMentionVersion *int64
		}
		if !httpx.Decode(w, r, &in) {
			return nil, errDecoded
		}
		if in.LarkOwnerMention == nil || in.LarkMentionVersion == nil {
			return nil, fault.Input(fault.CodeInvalid, "LarkOwnerMention")
		}
		e = m.d.Security.SetLarkOwnerMention(ctx, token, key, p.ID, *in.LarkOwnerMention, *in.LarkMentionVersion)
		return map[string]bool{"ok": e == nil}, e
	}
	if strings.HasSuffix(r.URL.Path, "/account/runtime") {
		var in struct {
			Subject string
			az.RuntimeChoice
			RuntimeVersion *int64
		}
		if !httpx.Decode(w, r, &in) {
			return nil, errDecoded
		}
		if in.RuntimeVersion == nil {
			return nil, fault.Input(fault.CodeInvalid, "RuntimeVersion")
		}
		e = m.d.Security.SetRuntime(ctx, token, key, in.Subject, in.RuntimeChoice, *in.RuntimeVersion)
		return map[string]bool{"ok": e == nil}, e
	}
	if strings.HasSuffix(r.URL.Path, "/account/runtime-report") {
		var in struct {
			Report         string
			RuntimeVersion int64
		}
		if !httpx.Decode(w, r, &in) {
			return nil, errDecoded
		}
		e = m.d.Security.ReportRuntime(ctx, token, key, p.ID, in.Report, in.RuntimeVersion)
		return map[string]bool{"ok": e == nil}, e
	}
	if strings.HasSuffix(r.URL.Path, "/account/password") {
		var in struct{ CurrentPassword, Password string }
		if !httpx.Decode(w, r, &in) {
			return nil, errDecoded
		}
		e = m.d.Security.ChangePassword(ctx, token, key, security.ChangePasswordInput{PasswordInput: security.PasswordInput{Tenant: p.Tenant, Subject: p.ID, Password: in.Password}, CurrentPassword: in.CurrentPassword})
		return map[string]bool{"ok": e == nil}, e
	}
	if strings.HasSuffix(r.URL.Path, "/account/description") {
		var in struct {
			Subject            string
			Description        *string
			DescriptionVersion *int64
		}
		if !httpx.Decode(w, r, &in) {
			return nil, errDecoded
		}
		if in.Description == nil || in.DescriptionVersion == nil {
			return nil, fault.Input(fault.CodeInvalid, "Description")
		}
		e = m.d.Security.SetDescription(ctx, token, key, in.Subject, *in.Description, *in.DescriptionVersion)
		return map[string]bool{"ok": e == nil}, e
	}
	if strings.HasSuffix(r.URL.Path, "/account/prompt") {
		var in struct {
			Subject       string
			Prompt        *string
			PromptVersion *int64
		}
		if !httpx.Decode(w, r, &in) {
			return nil, errDecoded
		}
		if in.Prompt == nil || in.PromptVersion == nil {
			return nil, fault.Input(fault.CodeInvalid, "Prompt")
		}
		e = m.d.Security.SetPrompt(ctx, token, key, in.Subject, *in.Prompt, *in.PromptVersion)
		return map[string]bool{"ok": e == nil}, e
	}
	if strings.HasSuffix(r.URL.Path, "/account/profile") {
		var in struct{ Name string }
		if !httpx.Decode(w, r, &in) {
			return nil, errDecoded
		}
		e = m.d.Security.Rename(ctx, token, key, security.RenameInput{Tenant: p.Tenant, Subject: p.ID, Name: in.Name})
		return map[string]bool{"ok": e == nil}, e
	}
	view, e := m.d.Queries.Viewer(ctx, token)
	if e != nil {
		return nil, e
	}
	if !view.CanAdmin {
		return nil, az.ErrForbidden
	}
	switch {
	case strings.HasSuffix(r.URL.Path, "/identities/rename"):
		var in struct{ Subject, Name string }
		if !httpx.Decode(w, r, &in) {
			return nil, errDecoded
		}
		e = m.d.Security.Rename(ctx, token, key, security.RenameInput{Tenant: p.Tenant, Subject: in.Subject, Name: in.Name})
		return map[string]bool{"ok": e == nil}, e
	case strings.HasSuffix(r.URL.Path, "/password"):
		var in struct{ Subject, Password string }
		if !httpx.Decode(w, r, &in) {
			return nil, errDecoded
		}
		e = m.d.Security.SetPassword(ctx, token, key, security.PasswordInput{Tenant: p.Tenant, Subject: in.Subject, Password: in.Password})
		return map[string]bool{"ok": e == nil}, e
	case strings.HasSuffix(r.URL.Path, "/identities"):
		var in struct {
			Subject, Kind, Password, Name string
			OwnerID                       *string
		}
		if !httpx.Decode(w, r, &in) {
			return nil, errDecoded
		}
		if in.Kind == "human" {
			if in.OwnerID != nil && *in.OwnerID != "" {
				return nil, fault.Input(fault.CodeInvalid, "OwnerID") // people have no owner
			}
			e = m.d.Security.CreateUser(ctx, token, key, security.UserInput{Tenant: p.Tenant, Username: in.Subject, Password: in.Password, Name: in.Name})
		} else {
			if in.Password != "" {
				return nil, fault.Input(fault.CodeInvalid, "Password") // Agents sign in with credentials
			}
			if in.OwnerID == nil {
				return nil, fault.Input(fault.CodeRequired, "OwnerID")
			}
			e = m.d.Security.Create(ctx, token, key, identity.Principal{Tenant: p.Tenant, ID: in.Subject, Kind: in.Kind, OwnerID: *in.OwnerID, Name: in.Name})
		}
		return map[string]bool{"ok": e == nil}, e
	case strings.HasSuffix(r.URL.Path, "/credentials/revoke"):
		var in struct{ CredentialID string }
		if !httpx.Decode(w, r, &in) {
			return nil, errDecoded
		}
		e = m.d.Security.Revoke(ctx, token, key, security.RevokeInput{Tenant: p.Tenant, CredentialID: in.CredentialID})
		return map[string]bool{"ok": e == nil}, e
	default:
		var in struct {
			Subject   string
			ExpiresAt time.Time
		}
		if !httpx.Decode(w, r, &in) {
			return nil, errDecoded
		}
		return m.d.Security.Issue(ctx, token, key, security.IssueInput{Tenant: p.Tenant, Subject: in.Subject, ExpiresAt: in.ExpiresAt})
	}
}
