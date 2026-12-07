package oauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lengzhao/taskloom/cap/identity"
	capsecurity "github.com/lengzhao/taskloom/cap/security"
	"github.com/lengzhao/taskloom/runtime/httpx"
)

type stubLogins struct {
	mu    sync.Mutex
	calls []capsecurity.ExternalLoginInput
	err   error
}

func (s *stubLogins) ExternalLogin(_ context.Context, in capsecurity.ExternalLoginInput) (capsecurity.Issued, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, in)
	if s.err != nil {
		return capsecurity.Issued{}, s.err
	}
	return capsecurity.Issued{ID: "c", Secret: "s", ExpiresAt: time.Now().Add(30 * 24 * time.Hour)}, nil
}

// fakeProvider is an OAuth server whose token and userinfo answers a test sets.
type fakeProvider struct {
	*httptest.Server
	mu         sync.Mutex
	form       url.Values
	bearer     string
	redirected url.Values
	token      func(w http.ResponseWriter)
	userinfo   func(w http.ResponseWriter)
}

func newProvider(t *testing.T) *fakeProvider {
	f := &fakeProvider{
		token: func(w http.ResponseWriter) { w.Write([]byte(`{"code":0,"access_token":"at","token_type":"Bearer"}`)) },
		userinfo: func(w http.ResponseWriter) {
			w.Write([]byte(`{"code":0,"data":{"user_id":"u1","name":"张三","tenant_key":"T"}}`))
		},
	}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.URL.Path {
		case "/token":
			r.ParseForm()
			f.form = r.PostForm
			f.token(w)
		case "/moved":
			r.ParseForm()
			f.redirected = r.PostForm
			w.Write([]byte(`{"access_token":"at"}`))
		case "/userinfo":
			f.bearer = r.Header.Get("Authorization")
			f.userinfo(w)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeProvider) provider() Provider {
	p := lark()
	p.AuthURL, p.TokenURL, p.UserinfoURL = f.URL+"/authorize", f.URL+"/token", f.URL+"/userinfo"
	return p
}

// harness mounts the module's routes under /v1, as the HTTP transport does.
func harness(t *testing.T, f *fakeProvider, logins *stubLogins) http.Handler {
	t.Helper()
	m, e := New(Config{Providers: []Provider{f.provider()}}, Deps{Logins: logins})
	if e != nil {
		t.Fatal(e)
	}
	mux := http.NewServeMux()
	for _, r := range m.Routes() {
		mux.Handle(r.Method+" /v1"+r.Path, r.Handler)
	}
	return mux
}

func get(h http.Handler, target string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", target, nil)
	r.Host = "127.0.0.1:8080" // local development: cookies are not Secure
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func cookie(w *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// start begins a login and returns the state and the state cookie.
func start(t *testing.T, h http.Handler) (string, *http.Cookie) {
	t.Helper()
	w := get(h, "/v1/session/oauth/lark")
	if w.Code != http.StatusFound {
		t.Fatalf("start = %d %s", w.Code, w.Body)
	}
	loc, _ := url.Parse(w.Header().Get("Location"))
	c := cookie(w, stateCookie)
	if c == nil {
		t.Fatal("no state cookie")
	}
	return loc.Query().Get("state"), c
}

func TestProvidersListsConfigured(t *testing.T) {
	h := harness(t, newProvider(t), &stubLogins{})
	w := get(h, "/v1/session/providers")
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `[{"ID":"lark","Label":"飞书"}]` {
		t.Fatalf("providers = %d %s", w.Code, w.Body)
	}
}

func TestStartRedirectsWithPKCE(t *testing.T) {
	f := newProvider(t)
	h := harness(t, f, &stubLogins{})
	w := get(h, "/v1/session/oauth/lark")
	if w.Code != http.StatusFound {
		t.Fatalf("start = %d", w.Code)
	}
	loc, _ := url.Parse(w.Header().Get("Location"))
	q := loc.Query()
	if loc.Scheme+"://"+loc.Host+loc.Path != f.URL+"/authorize" || q.Get("response_type") != "code" || q.Get("client_id") != "cli" ||
		q.Get("redirect_uri") != f.provider().RedirectURL || q.Get("code_challenge_method") != "S256" ||
		q.Get("scope") != "contact:user.employee_id:readonly" || q.Get("state") == "" || q.Get("code_challenge") != q.Get("state") {
		t.Fatalf("authorize URL = %s", loc)
	}
	c := cookie(w, stateCookie)
	if c == nil || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/v1/session/oauth/lark" || c.MaxAge != 600 || c.Secure {
		t.Fatalf("state cookie = %+v", c)
	}
	if w := get(h, "/v1/session/oauth/nobody"); w.Code != 404 {
		t.Fatalf("unknown provider = %d", w.Code)
	}
}

func TestCallbackSuccess(t *testing.T) {
	f := newProvider(t)
	logins := &stubLogins{}
	h := harness(t, f, logins)
	state, c := start(t, h)
	w := get(h, "/v1/session/oauth/lark/callback?code=c&state="+url.QueryEscape(state), c)
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") || !strings.Contains(w.Body.String(), `location.replace("../../../app")`) {
		t.Fatalf("callback = %d %s %s", w.Code, w.Header(), w.Body)
	}
	verifier := f.form.Get("code_verifier")
	sum := sha256.Sum256([]byte(verifier))
	if f.form.Get("grant_type") != "authorization_code" || f.form.Get("code") != "c" || f.form.Get("client_id") != "cli" ||
		f.form.Get("client_secret") != "secret" || f.form.Get("redirect_uri") != f.provider().RedirectURL ||
		verifier == "" || base64.RawURLEncoding.EncodeToString(sum[:]) != state {
		t.Fatalf("token form = %v", f.form)
	}
	if f.bearer != "Bearer at" {
		t.Fatalf("userinfo auth = %q", f.bearer)
	}
	if len(logins.calls) != 1 || logins.calls[0] != (capsecurity.ExternalLoginInput{Subject: "lark:u1", Name: "张三"}) {
		t.Fatalf("logins = %+v", logins.calls)
	}
	session := cookie(w, httpx.SessionCookie)
	if session == nil || session.Value != "s" || !session.HttpOnly || session.SameSite != http.SameSiteStrictMode || session.Path != "/" ||
		session.MaxAge < 30*24*3600-60 || session.MaxAge > 30*24*3600 {
		t.Fatalf("session = %+v", session)
	}
	if cleared := cookie(w, stateCookie); cleared == nil || cleared.MaxAge >= 0 {
		t.Fatalf("state cookie kept: %+v", cleared)
	}
}

func TestCallbackFailures(t *testing.T) {
	bad := map[string]func(f *fakeProvider) (query string, keepCookie bool){
		"no cookie":      func(f *fakeProvider) (string, bool) { return "code=c&state=STATE", false },
		"state mismatch": func(f *fakeProvider) (string, bool) { return "code=c&state=other", true },
		"denied":         func(f *fakeProvider) (string, bool) { return "error=access_denied&state=STATE", true },
		"token 500": func(f *fakeProvider) (string, bool) {
			f.token = func(w http.ResponseWriter) { w.WriteHeader(500) }
			return "code=c&state=STATE", true
		},
		"no access token": func(f *fakeProvider) (string, bool) {
			f.token = func(w http.ResponseWriter) { w.Write([]byte(`{"code":20003}`)) }
			return "code=c&state=STATE", true
		},
		"userinfo not json": func(f *fakeProvider) (string, bool) {
			f.userinfo = func(w http.ResponseWriter) { w.Write([]byte("<html>")) }
			return "code=c&state=STATE", true
		},
		"userinfo too big": func(f *fakeProvider) (string, bool) {
			f.userinfo = func(w http.ResponseWriter) {
				w.Write([]byte(`{"data":{"user_id":"u1","tenant_key":"T","pad":"` + strings.Repeat("x", 2<<20) + `"}}`))
			}
			return "code=c&state=STATE", true
		},
		"other tenant": func(f *fakeProvider) (string, bool) {
			f.userinfo = func(w http.ResponseWriter) { w.Write([]byte(`{"data":{"user_id":"u1","tenant_key":"X"}}`)) }
			return "code=c&state=STATE", true
		},
	}
	for name, setup := range bad {
		f := newProvider(t)
		logins := &stubLogins{}
		h := harness(t, f, logins)
		state, c := start(t, h)
		query, keep := setup(f)
		var cookies []*http.Cookie
		if keep {
			cookies = append(cookies, c)
		}
		w := get(h, "/v1/session/oauth/lark/callback?"+strings.Replace(query, "STATE", url.QueryEscape(state), 1), cookies...)
		if w.Code != http.StatusFound || w.Header().Get("Location") != "../../../app?login=failed" {
			t.Errorf("%s: %d %q", name, w.Code, w.Header().Get("Location"))
		}
		if len(logins.calls) != 0 {
			t.Errorf("%s: logged in %+v", name, logins.calls)
		}
		if keep {
			if cleared := cookie(w, stateCookie); cleared == nil || cleared.MaxAge >= 0 {
				t.Errorf("%s: state cookie kept", name)
			}
		}
		if cookie(w, httpx.SessionCookie) != nil {
			t.Errorf("%s: session issued", name)
		}
	}
}

func TestCallbackReplayFails(t *testing.T) {
	f := newProvider(t)
	logins := &stubLogins{}
	h := harness(t, f, logins)
	state, c := start(t, h)
	target := "/v1/session/oauth/lark/callback?code=c&state=" + url.QueryEscape(state)
	if w := get(h, target, c); w.Code != 200 {
		t.Fatalf("first = %d", w.Code)
	}
	// The browser dropped the cookie, so a replayed callback fails before it
	// reaches the provider. (Resending a copied cookie reaches the provider,
	// which accepts a code only once.)
	if w := get(h, target); w.Code != http.StatusFound {
		t.Fatalf("replay = %d", w.Code)
	}
	if len(logins.calls) != 1 {
		t.Fatalf("logins = %d", len(logins.calls))
	}
}

func TestCallbackLoginRejected(t *testing.T) {
	logins := &stubLogins{err: identity.ErrUnauthenticated}
	h := harness(t, newProvider(t), logins)
	state, c := start(t, h)
	w := get(h, "/v1/session/oauth/lark/callback?code=c&state="+url.QueryEscape(state), c)
	if w.Code != http.StatusFound || w.Header().Get("Location") != "../../../app?login=failed" || cookie(w, httpx.SessionCookie) != nil {
		t.Fatalf("rejected = %d %q", w.Code, w.Header().Get("Location"))
	}
}

func TestCookiesSecureOffLoopback(t *testing.T) {
	h := harness(t, newProvider(t), &stubLogins{})
	r := httptest.NewRequest("GET", "https://taskloom.example.com/v1/session/oauth/lark", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	state, _ := url.Parse(w.Header().Get("Location"))
	c := cookie(w, stateCookie)
	if c == nil || !c.Secure {
		t.Fatalf("state cookie = %+v", c)
	}
	r = httptest.NewRequest("GET", "https://taskloom.example.com/v1/session/oauth/lark/callback?code=c&state="+url.QueryEscape(state.Query().Get("state")), nil)
	r.AddCookie(c)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if s := cookie(w, httpx.SessionCookie); s == nil || !s.Secure {
		t.Fatalf("session cookie = %+v", s)
	}
}

// A token endpoint that redirects must not get the client secret re-sent to
// wherever it points: redirects are not followed.
func TestTokenRedirectNotFollowed(t *testing.T) {
	f := newProvider(t)
	f.token = func(w http.ResponseWriter) {
		w.Header().Set("Location", f.URL+"/moved")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}
	logins := &stubLogins{}
	h := harness(t, f, logins)
	state, c := start(t, h)
	w := get(h, "/v1/session/oauth/lark/callback?code=c&state="+url.QueryEscape(state), c)
	if w.Code != http.StatusFound || f.redirected != nil || len(logins.calls) != 0 {
		t.Fatalf("redirect followed: %d %v %+v", w.Code, f.redirected, logins.calls)
	}
}
