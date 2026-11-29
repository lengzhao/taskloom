// Package oauth signs people in through configured OAuth 2.0 providers
// (authorization code with PKCE, then the provider's userinfo endpoint).
// Everything external happens before, and outside, the one transaction that
// ExternalLogin runs; no provider token is ever stored.
package oauth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/lengzhao/pluginkit"
	"github.com/lengzhao/taskloom/cap/httpapi"
	capsecurity "github.com/lengzhao/taskloom/cap/security"
	"github.com/lengzhao/taskloom/runtime/httpx"
)

const (
	stateCookie = "taskloom_oauth"
	stateMaxAge = 600     // seconds a person has to finish at the provider
	maxBody     = 1 << 20 // bytes read from a token or userinfo response
	failed      = "../../../app?login=failed"
)

// bounce sets nothing itself: a cross-site redirect chain would not carry the
// Strict session cookie to /v1/app, so a same-site page takes the last step.
const bounce = `<!doctype html><meta charset="utf-8"><title>Taskloom</title><script>location.replace("../../../app")</script>`

type Deps struct {
	Logins capsecurity.ExternalLogin `json:"logins"`
}

type Module struct {
	c         Config
	d         Deps
	providers map[string]Provider
	client    *http.Client
}

func init() { pluginkit.Register("identity/oauth", New) }

func New(c Config, d Deps) (*Module, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	if d.Logins == nil {
		return nil, errors.New("external login capability required")
	}
	// Redirects are not followed: a moved token endpoint would otherwise get
	// the client secret and verifier re-sent to wherever it points, and an
	// https endpoint could hand the request to plain http.
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	m := &Module{c: c, d: d, providers: map[string]Provider{}, client: client}
	for _, p := range c.Providers {
		m.providers[p.ID] = p
	}
	return m, nil
}

func (m *Module) Routes() []httpapi.Route {
	return []httpapi.Route{
		{Method: "GET", Path: "/session/providers", Operation: "session.providers", Handler: http.HandlerFunc(m.list)},
		{Method: "GET", Path: "/session/oauth/{provider}", Operation: "session.oauth.start", Handler: http.HandlerFunc(m.start)},
		{Method: "GET", Path: "/session/oauth/{provider}/callback", Operation: "session.oauth.callback", Handler: http.HandlerFunc(m.callback)},
	}
}

func (m *Module) list(w http.ResponseWriter, _ *http.Request) {
	type entry struct{ ID, Label string }
	list := make([]entry, 0, len(m.c.Providers))
	for _, p := range m.c.Providers {
		list = append(list, entry{p.ID, p.Label})
	}
	httpx.Write(w, list)
}

// start sends the person to the provider. One random verifier is the whole
// secret: the state and the PKCE challenge are both its SHA-256, so the
// callback recomputes the state from the cookie instead of storing it twice.
func (m *Module) start(w http.ResponseWriter, r *http.Request) {
	p, ok := m.providers[r.PathValue("provider")]
	if !ok {
		httpx.Reject(w, http.StatusNotFound, "unknown_provider", "未知的登录来源")
		return
	}
	raw := make([]byte, 32)
	rand.Read(raw)
	verifier := base64.RawURLEncoding.EncodeToString(raw)
	state := challenge(verifier)
	target, e := url.Parse(p.AuthURL)
	if e != nil {
		httpx.Reject(w, http.StatusInternalServerError, "provider_misconfigured", "登录来源配置错误")
		return
	}
	q := target.Query()
	q.Set("response_type", "code")
	q.Set("client_id", p.ClientID)
	q.Set("redirect_uri", p.RedirectURL)
	q.Set("scope", strings.Join(p.Scopes, " "))
	q.Set("state", state)
	q.Set("code_challenge", state)
	q.Set("code_challenge_method", "S256")
	target.RawQuery = q.Encode()
	m.setState(w, r, r.URL.Path, verifier, stateMaxAge)
	http.Redirect(w, r, target.String(), http.StatusFound)
}

// setState is Lax because the callback arrives from the provider's site, and
// scoped to this provider's paths so no other route ever sees it.
func (m *Module) setState(w http.ResponseWriter, r *http.Request, path, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: stateCookie, Value: value, Path: path, MaxAge: maxAge, HttpOnly: true, Secure: !httpx.LoopbackHost(r.Host), SameSite: http.SameSiteLaxMode})
}

func challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func (m *Module) callback(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("provider")
	p, ok := m.providers[id]
	if !ok {
		httpx.Reject(w, http.StatusNotFound, "unknown_provider", "未知的登录来源")
		return
	}
	// The cookie is single-use whatever happens next.
	verifier := ""
	if c, e := r.Cookie(stateCookie); e == nil {
		verifier = c.Value
	}
	m.setState(w, r, strings.TrimSuffix(r.URL.Path, "/callback"), "", -1)
	fail := func(reason string) {
		slog.Warn("oauth login failed", "provider", id, "reason", reason)
		// A relative Location keeps the API prefix without knowing it.
		w.Header().Set("Location", failed)
		w.WriteHeader(http.StatusFound)
	}
	q := r.URL.Query()
	if verifier == "" || q.Get("error") != "" || q.Get("code") == "" ||
		subtle.ConstantTimeCompare([]byte(challenge(verifier)), []byte(q.Get("state"))) != 1 {
		fail("state")
		return
	}
	token, reason := m.exchange(r, p, q.Get("code"), verifier)
	if reason != "" {
		fail(reason)
		return
	}
	info, reason := m.userinfo(r, p, token)
	if reason != "" {
		fail(reason)
		return
	}
	subject, name, reason := identify(p, info)
	if reason != "" {
		fail(reason)
		return
	}
	issued, e := m.d.Logins.ExternalLogin(r.Context(), capsecurity.ExternalLoginInput{Subject: p.ID + ":" + subject, Name: name})
	if e != nil {
		fail("login")
		return
	}
	httpx.SetSession(w, r, issued.Secret, int(time.Hour/time.Second))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write([]byte(bounce))
}

func (m *Module) exchange(r *http.Request, p Provider, code, verifier string) (string, string) {
	form := url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {p.RedirectURL},
		"client_id": {p.ClientID}, "client_secret": {p.ClientSecret}, "code_verifier": {verifier},
	}
	req, e := http.NewRequestWithContext(r.Context(), http.MethodPost, p.TokenURL, strings.NewReader(form.Encode()))
	if e != nil {
		return "", "token"
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	body, ok := m.fetch(req)
	var reply struct {
		AccessToken string `json:"access_token"`
	}
	if !ok || json.Unmarshal(body, &reply) != nil || reply.AccessToken == "" {
		return "", "token"
	}
	return reply.AccessToken, ""
}

func (m *Module) userinfo(r *http.Request, p Provider, token string) ([]byte, string) {
	req, e := http.NewRequestWithContext(r.Context(), http.MethodGet, p.UserinfoURL, nil)
	if e != nil {
		return nil, "userinfo"
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	body, ok := m.fetch(req)
	if !ok {
		return nil, "userinfo"
	}
	return body, ""
}

// fetch accepts only a 2xx answer no larger than maxBody.
func (m *Module) fetch(req *http.Request) ([]byte, bool) {
	res, e := m.client.Do(req)
	if e != nil {
		return nil, false
	}
	defer res.Body.Close()
	body, e := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if e != nil || len(body) > maxBody || res.StatusCode < 200 || res.StatusCode > 299 {
		return nil, false
	}
	return body, true
}
