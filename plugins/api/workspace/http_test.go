package workspace_test

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/gorilla/websocket"
	"github.com/lengzhao/taskloom/cap/changes"
	"github.com/lengzhao/taskloom/cap/record"
	capsecurity "github.com/lengzhao/taskloom/cap/security"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/lengzhao/pluginkit/build"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/lifecycle"
	"github.com/lengzhao/taskloom/cap/unitofwork"
	_ "github.com/lengzhao/taskloom/plugins"
	"github.com/lengzhao/taskloom/plugins/security"
	transport "github.com/lengzhao/taskloom/plugins/transport/http"
	"github.com/lengzhao/taskloom/runtime/config"
)

func TestStreamCommitReplayAndRevoke(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	overlay := filepath.Join(dir, "config.yaml")
	raw, _ := json.Marshal(map[string]any{"http": map[string]any{"config": map[string]any{"listen": "127.0.0.1:0"}}, "sql": map[string]any{"config": map[string]any{"dsn": filepath.Join(dir, "db")}}})
	if e := os.WriteFile(overlay, raw, 0600); e != nil {
		t.Fatal(e)
	}
	_, graph, e := config.BuildFiles(ctx, "../../../base.yaml", overlay)
	if e != nil {
		t.Fatal(e)
	}
	storage, ok := build.GetByID[lifecycle.Resource](graph, "sql")
	if !ok {
		t.Fatal("sql missing")
	}
	if e = storage.Open(ctx); e != nil {
		t.Fatal(e)
	}
	defer storage.Close(ctx)
	sec, _ := build.GetByID[*security.Service](graph, "security")
	if e := sec.Bootstrap(ctx, security.AdminInput{Tenant: "t", Subject: "u", Operator: "test", Reason: "test", Password: "UserPassword123!"}); e != nil {
		t.Fatal(e)
	}
	issued, e := sec.Login(ctx, capsecurity.LoginInput{Tenant: "t", Username: "u", Password: "UserPassword123!"})
	if e != nil {
		t.Fatal(e)
	}

	server, _ := build.GetByID[*transport.Server](graph, "http")
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	exited := make(chan error, 1)
	go func() { exited <- server.Run(runCtx) }()
	select {
	case <-server.Ready():
	case err := <-exited:
		t.Fatal(err)
	case <-time.After(10 * time.Second):
		t.Fatal("startup timeout")
	}
	defer server.Stop(ctx)
	endpoint := "ws://" + server.Address() + "/v1/changes/ws"
	dial := func(cursor string) *websocket.Conn {
		c, _, err := websocket.DefaultDialer.Dial(endpoint+"?cursor="+cursor, http.Header{"Authorization": {"Bearer " + issued.Secret}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	read := func(c *websocket.Conn) changes.Page {
		c.SetReadDeadline(time.Now().Add(3 * time.Second))
		var page changes.Page
		if err := c.ReadJSON(&page); err != nil {
			t.Fatal(err)
		}
		return page
	}
	c := dial("")
	start := read(c)
	if start.Cursor == "" || len(start.Changes) != 0 {
		t.Fatal(start)
	}
	tx, _ := build.GetByID[unitofwork.Manager](graph, "sql")
	events, _ := build.GetByID[record.EventLog](graph, "sql")
	appendChange := func(ctx context.Context) error {
		return events.AppendEvent(ctx, record.Event{Tenant: "t", Kind: record.EventAccessChanged})
	}
	signal := events.EventSignal()
	if err := tx.Do(ctx, func(ctx context.Context) error {
		if err := appendChange(ctx); err != nil {
			return err
		}
		return context.Canceled
	}); err == nil {
		t.Fatal("expected rollback")
	}
	select {
	case <-signal:
		t.Fatal("rollback signalled")
	default:
	}
	if err := tx.Do(ctx, appendChange); err != nil {
		t.Fatal(err)
	}
	page := read(c)
	if len(page.Changes) != 1 || page.Changes[0].Kind != "access.changed" || page.Cursor == start.Cursor {
		t.Fatal(page)
	}
	c.Close()
	c = dial(start.Cursor)
	if replay := read(c); replay.Cursor != page.Cursor || len(replay.Changes) != 1 {
		t.Fatal(replay)
	}
	if err := sec.Revoke(ctx, issued.Secret, "revoke", capsecurity.RevokeInput{Tenant: "t", CredentialID: issued.ID}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.ReadMessage(); !websocket.IsCloseError(err, websocket.CloseGoingAway) {
		t.Fatal(err)
	}
	issued, e = sec.Login(ctx, capsecurity.LoginInput{Tenant: "t", Username: "u", Password: "UserPassword123!"})
	if e != nil {
		t.Fatal(e)
	}
	c = dial("")
	read(c)
	deadline, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := server.Stop(deadline); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.ReadMessage(); !websocket.IsCloseError(err, websocket.CloseAbnormalClosure, websocket.CloseGoingAway) {
		t.Fatal(err)
	}
	select {
	case err := <-exited:
		if err != nil {
			t.Fatal(err)
		}
	case <-deadline.Done():
		t.Fatal("server still running")
	}

}

func TestHTTPAuthenticatedWorkspaceLoop(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	overlay := filepath.Join(dir, "config.yaml")
	raw, _ := json.Marshal(map[string]any{"sql": map[string]any{"config": map[string]any{"dsn": filepath.Join(dir, "db")}}})
	if e := os.WriteFile(overlay, raw, 0600); e != nil {
		t.Fatal(e)
	}
	_, graph, e := config.BuildFiles(ctx, "../../../base.yaml", overlay)
	if e != nil {
		t.Fatal(e)
	}
	storage, ok := build.GetByID[lifecycle.Resource](graph, "sql")
	if !ok {
		t.Fatal("sql missing")
	}
	if e = storage.Open(ctx); e != nil {
		t.Fatal(e)
	}
	defer storage.Close(ctx)
	sec, _ := build.GetByID[*security.Service](graph, "security")
	if e := sec.Bootstrap(ctx, security.AdminInput{Tenant: "t", Subject: "u", Operator: "test", Reason: "test", Password: "UserPassword123!"}); e != nil {
		t.Fatal(e)
	}
	issued, e := sec.Login(ctx, capsecurity.LoginInput{Tenant: "t", Username: "u", Password: "UserPassword123!"})
	if e != nil {
		t.Fatal(e)
	}

	mux, _ := build.GetByID[http.Handler](graph, "http")
	var cookie *http.Cookie
	request := func(method, path string, body any, key string, bearer bool) *httptest.ResponseRecorder {
		t.Helper()
		b, _ := json.Marshal(body)
		r := httptest.NewRequest(method, path, bytes.NewReader(b))
		r.Header.Set("Idempotency-Key", key)
		r.Header.Set("X-Taskloom-Request", "1")
		r.Header.Set("Origin", "http://127.0.0.1:8080")
		if bearer {
			r.Header.Set("Authorization", "Bearer "+issued.Secret)
		} else if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	if w := request("GET", "/v1/app", nil, "", false); w.Code != 200 || bytes.Contains(w.Body.Bytes(), []byte("显式授予访问权限")) || bytes.Contains(w.Body.Bytes(), []byte("/grants")) {
		t.Fatal("legacy authorization UI remains")
	}
	if w := request("POST", "/v1/grants", map[string]any{"Action": "task.read"}, "old-api", true); w.Code != 404 {
		t.Fatal("legacy grant route exists", w.Code)
	}
	if e = sec.CreateUser(ctx, issued.Secret, "new-member", capsecurity.UserInput{Tenant: "t", Username: "member", Password: "UserPassword123!"}); e != nil {
		t.Fatal(e)
	}
	if w := request("POST", "/v1/admin/members", map[string]any{"Subject": "member", "Role": "member", "Active": false}, "deactivate", true); w.Code != 200 {
		t.Fatal("member management", w.Code, w.Body.String())
	}
	if w := request("POST", "/v1/admin/members", map[string]any{"Subject": "member", "Role": "member", "Active": true, "Action": "task.edit"}, "arbitrary-permission", true); w.Code != 400 {
		t.Fatal("arbitrary action accepted", w.Code)
	}
	if w := request("GET", "/v1/tasks", nil, "", false); w.Code != 401 {
		t.Fatalf("anonymous %d", w.Code)
	}
	// A credential issued elsewhere never becomes a browser session.
	if w := request("POST", "/v1/session", nil, "", true); w.Code != 400 || len(w.Result().Cookies()) != 0 {
		t.Fatal("credential login accepted", w.Code)
	}
	w := request("POST", "/v1/session", map[string]string{"Username": "u", "Password": "UserPassword123!"}, "", false)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	cookie = w.Result().Cookies()[0]
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Value == issued.Secret {
		t.Fatal("session cookie protection")
	}
	w = request("POST", "/v1/projects", map[string]any{"Name": "闭环"}, "project", false)
	var project struct{ ID string }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &project) != nil || project.ID == "" {
		t.Fatal(w.Code, w.Body.String())
	}
	w = request("POST", "/v1/tasks", map[string]any{"ProjectID": project.ID, "Title": "可用闭环", "Goal": "跑通"}, "create", false)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var created struct{ Task struct{ ID string } }
	if e = json.Unmarshal(w.Body.Bytes(), &created); e != nil {
		t.Fatal(e)
	}
	path := "/v1/tasks/" + created.Task.ID
	w = request("GET", "/v1/people", nil, "", false)
	if w.Code != 200 || !bytes.Contains(w.Body.Bytes(), []byte(`"Subject":"u"`)) || bytes.Contains(w.Body.Bytes(), []byte(`"Subject":"member"`)) || bytes.Contains(w.Body.Bytes(), []byte("Digest")) {
		t.Fatal("people route", w.Code, w.Body.String())
	}
	w = request("POST", path+"/commits", map[string]string{"Body": "评论"}, "comment", false)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	w = request("GET", path, nil, "", false)
	if w.Code != 200 || !bytes.Contains(w.Body.Bytes(), []byte("评论")) {
		t.Fatal(w.Code, w.Body.String())
	}
	w = request("POST", path+"/commits", map[string]string{"Body": "伪造", "Kind": "result"}, "invalid", false)
	if w.Code != 400 {
		t.Fatal("arbitrary kind accepted", w.Code)
	}

	if e = sec.Revoke(ctx, issued.Secret, "revoke", capsecurity.RevokeInput{Tenant: "t", CredentialID: issued.ID}); e != nil {
		t.Fatal(e)
	}
	if w = request("GET", path, nil, "", true); w.Code != 401 {
		t.Fatal("revoked credential", w.Code)
	}
	// The session is its own credential: revoking another one leaves it alone.
	if w = request("GET", path, nil, "", false); w.Code != 200 {
		t.Fatal("session depended on another credential", w.Code)
	}

	oldCookie := cookie
	w = request("DELETE", "/v1/session", nil, "", false)
	if w.Code != 200 {
		t.Fatal("logout", w.Code)
	}
	cookie = oldCookie
	// Logout revoked the credential itself, not just a server-side entry.
	w = request("GET", path, nil, "", false)
	if w.Code != 401 {
		t.Fatal("logged out cookie reusable", w.Code)
	}
	if w = request("DELETE", "/v1/session", nil, "", false); w.Code != 200 {
		t.Fatal("logout of an ended session", w.Code)
	}
	r := httptest.NewRequest("POST", "/v1/tasks", io.NopCloser(bytes.NewReader([]byte(`{"Title":"csrf"}`))))
	r.AddCookie(cookie)
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("csrf allowed")
	}
	r = httptest.NewRequest("GET", "/v1/tasks", nil)
	r.Header.Set("Origin", "https://evil.invalid")
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("origin allowed")
	}
}

func TestProfileAndAdminRenameRoutes(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	overlay := filepath.Join(dir, "config.json")
	raw, _ := json.Marshal(map[string]any{"sql": map[string]any{"config": map[string]any{"dsn": filepath.Join(dir, "db")}}})
	if e := os.WriteFile(overlay, raw, 0600); e != nil {
		t.Fatal(e)
	}
	_, graph, e := config.BuildFiles(ctx, "../../../base.yaml", overlay)
	if e != nil {
		t.Fatal(e)
	}
	storage, _ := build.GetByID[lifecycle.Resource](graph, "sql")
	if e = storage.Open(ctx); e != nil {
		t.Fatal(e)
	}
	defer storage.Close(ctx)
	sec, _ := build.GetByID[*security.Service](graph, "security")
	if e := sec.Bootstrap(ctx, security.AdminInput{Tenant: "t", Subject: "admin", Operator: "test", Reason: "fixture", Password: "AdminPassword123!"}); e != nil {
		t.Fatal(e)
	}
	admin, e := sec.Login(ctx, capsecurity.LoginInput{Tenant: "t", Username: "admin", Password: "AdminPassword123!"})
	if e != nil {
		t.Fatal(e)
	}
	mux, _ := build.GetByID[http.Handler](graph, "http")
	request := func(token, method, path, key string, body any) *httptest.ResponseRecorder {
		t.Helper()
		b, _ := json.Marshal(body)
		r := httptest.NewRequest(method, "/v1"+path, bytes.NewReader(b))
		r.Header.Set("Origin", "http://127.0.0.1:8080")
		r.Header.Set("X-Taskloom-Request", "1")
		r.Header.Set("Idempotency-Key", key)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	must := func(w *httptest.ResponseRecorder, status int) {
		t.Helper()
		if w.Code != status {
			t.Fatalf("status %d expected %d", w.Code, status)
		}
	}
	must(request(admin.Secret, "POST", "/admin/identities", "create-user", map[string]any{"Subject": "user", "Kind": "human", "Password": "userPassword123!", "Name": "新人"}), 200)
	members := request(admin.Secret, "GET", "/admin/members", "", nil)
	must(members, 200)
	if !bytes.Contains(members.Body.Bytes(), []byte(`"Name":"新人"`)) {
		t.Fatal("created name missing", members.Body.String())
	}
	user, e := sec.Login(ctx, capsecurity.LoginInput{Tenant: "t", Username: "user", Password: "userPassword123!"})
	if e != nil {
		t.Fatal(e)
	}
	mention := map[string]any{"LarkOwnerMention": false, "LarkMentionVersion": 0}
	must(request(user.Secret, "POST", "/account/lark-mention", "mute", mention), 200)
	meMention := request(user.Secret, "GET", "/me", "", nil)
	must(meMention, 200)
	if !bytes.Contains(meMention.Body.Bytes(), []byte(`"LarkOwnerMention":false`)) || !bytes.Contains(meMention.Body.Bytes(), []byte(`"LarkMentionVersion":1`)) {
		t.Fatal(meMention.Body.String())
	}
	mention["Subject"] = "admin"
	must(request(user.Secret, "POST", "/account/lark-mention", "override", mention), 400)
	must(request(user.Secret, "POST", "/account/profile", "self", map[string]any{"Name": "小明"}), 200)
	desc := map[string]any{"Subject": "user", "Description": "开发", "DescriptionVersion": 0}
	must(request(user.Secret, "POST", "/account/description", "describe", desc), 200)
	must(request(user.Secret, "POST", "/account/description", "stale", desc), 409)
	must(request(admin.Secret, "POST", "/account/description", "other", desc), 403)
	if data := request(user.Secret, "GET", "/people", "", nil).Body.String(); !bytes.Contains([]byte(data), []byte(`"Description":"开发"`)) || !bytes.Contains([]byte(data), []byte(`"DescriptionVersion":1`)) {
		t.Fatal(data)
	}
	me := request(user.Secret, "GET", "/me", "", nil)
	must(me, 200)
	if !bytes.Contains(me.Body.Bytes(), []byte(`"Name":"小明"`)) {
		t.Fatal("me name", me.Body.String())
	}
	must(request(user.Secret, "POST", "/account/profile", "", map[string]any{"Name": "x"}), 400)
	must(request(user.Secret, "POST", "/account/profile", "unknown", map[string]any{"Name": "x", "Subject": "admin"}), 400)
	must(request(user.Secret, "POST", "/admin/identities/rename", "member-renames-admin", map[string]any{"Subject": "admin", "Name": "x"}), 403)
	must(request(admin.Secret, "POST", "/admin/identities/rename", "admin-renames", map[string]any{"Subject": "user", "Name": "阿明"}), 200)
	// An ID containing "/" is just a body field.
	must(request(admin.Secret, "POST", "/admin/identities", "create-slash", map[string]any{"Subject": "ops/space", "Kind": "agent", "OwnerID": "user"}), 200)
	must(request(admin.Secret, "POST", "/admin/identities/rename", "rename-slash", map[string]any{"Subject": "ops/space", "Name": "运维"}), 200)
	if members = request(admin.Secret, "GET", "/admin/members", "", nil); !bytes.Contains(members.Body.Bytes(), []byte(`"Name":"运维"`)) {
		t.Fatal("slash id rename", members.Body.String())
	}
	if me = request(user.Secret, "GET", "/me", "", nil); !bytes.Contains(me.Body.Bytes(), []byte(`"Name":"阿明"`)) {
		t.Fatal("admin rename", me.Body.String())
	}
}

func TestHTTPMemberAdministration(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	overlay := filepath.Join(dir, "config.json")
	raw, _ := json.Marshal(map[string]any{"sql": map[string]any{"config": map[string]any{"dsn": filepath.Join(dir, "db")}}})
	if e := os.WriteFile(overlay, raw, 0600); e != nil {
		t.Fatal(e)
	}
	_, graph, e := config.BuildFiles(ctx, "../../../base.yaml", overlay)
	if e != nil {
		t.Fatal(e)
	}
	storage, _ := build.GetByID[lifecycle.Resource](graph, "sql")
	if e = storage.Open(ctx); e != nil {
		t.Fatal(e)
	}
	defer storage.Close(ctx)
	sec, _ := build.GetByID[*security.Service](graph, "security")
	if e := sec.Bootstrap(ctx, security.AdminInput{Tenant: "t", Subject: "admin", Operator: "test", Reason: "fixture", Password: "AdminPassword123!"}); e != nil {
		t.Fatal(e)
	}
	admin, e := sec.Login(ctx, capsecurity.LoginInput{Tenant: "t", Username: "admin", Password: "AdminPassword123!"})
	if e != nil {
		t.Fatal(e)
	}
	mux, _ := build.GetByID[http.Handler](graph, "http")
	request := func(token, method, path, key string, body any) *httptest.ResponseRecorder {
		t.Helper()
		b, _ := json.Marshal(body)
		r := httptest.NewRequest(method, "/v1"+path, bytes.NewReader(b))
		r.Header.Set("Origin", "http://127.0.0.1:8080")
		r.Header.Set("X-Taskloom-Request", "1")
		r.Header.Set("Idempotency-Key", key)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	must := func(w *httptest.ResponseRecorder, status int) {
		t.Helper()
		if w.Code != status {
			t.Fatalf("status %d expected %d", w.Code, status)
		}
	}
	must(request("", "GET", "/admin/members", "", nil), 401)
	me := request(admin.Secret, "GET", "/me", "", nil)
	must(me, 200)
	if !bytes.Contains(me.Body.Bytes(), []byte(`"CanAdmin":true`)) {
		t.Fatal("admin entry missing")
	}
	must(request(admin.Secret, "POST", "/admin/identities", "create-user", map[string]any{"Subject": "user", "Kind": "human", "Password": "userPassword123!"}), 200)
	must(request(admin.Secret, "POST", "/admin/identities", "cross-tenant", map[string]any{"Subject": "foreign", "Kind": "human", "Tenant": "other"}), 400)
	must(request(admin.Secret, "POST", "/admin/identities", "privilege", map[string]any{"Subject": "evil", "Kind": "human", "Role": "admin"}), 400)
	must(request(admin.Secret, "POST", "/admin/identities", "missing-owner", map[string]any{"Subject": "agent", "Kind": "agent"}), 400)
	must(request(admin.Secret, "POST", "/admin/identities", "create-agent", map[string]any{"Subject": "agent", "Kind": "agent", "OwnerID": "user"}), 200)
	expires := time.Now().Add(time.Hour)
	input := map[string]any{"Subject": "user", "ExpiresAt": expires}
	// People hold issued credentials too; they act exactly as the person.
	personalResp := request(admin.Secret, "POST", "/admin/credentials", "issue-user", input)
	must(personalResp, 200)
	var personal capsecurity.Issued
	json.Unmarshal(personalResp.Body.Bytes(), &personal)
	personalMe := request(personal.Secret, "GET", "/me", "", nil)
	must(personalMe, 200)
	if !bytes.Contains(personalMe.Body.Bytes(), []byte(`"Subject":"user"`)) {
		t.Fatal("personal credential identity", personalMe.Body.String())
	}
	user, e := sec.Login(ctx, capsecurity.LoginInput{Tenant: "t", Username: "user", Password: "userPassword123!"})
	if e != nil {
		t.Fatal(e)
	}
	public := map[string]any{"Subject": "shared", "Kind": "agent", "OwnerID": ""}
	must(request(user.Secret, "POST", "/admin/identities", "bad-public", public), 403)
	must(request(admin.Secret, "POST", "/admin/identities", "create-public", public), 200)
	must(request(user.Secret, "POST", "/admin/credentials", "bad-admin-issue", map[string]any{"Subject": "shared", "ExpiresAt": expires}), 403)
	must(request(user.Secret, "POST", "/agents/shared/credentials", "bad-agent-issue", map[string]any{"ExpiresAt": expires}), 403)
	must(request(personal.Secret, "POST", "/agents/shared/sessions", "bad-session", map[string]any{}), 403)
	for _, token := range []string{user.Secret, admin.Secret} {
		for _, path := range []string{"/people", "/agents"} {
			res := request(token, "GET", path, "", nil)
			must(res, 200)
			if bytes.Contains(res.Body.Bytes(), []byte(`"Subject":"shared"`)) != (path == "/people") {
				t.Fatal(path, res.Body.String())
			}
		}
	}
	prompt := map[string]any{"Subject": "shared", "Prompt": "test", "PromptVersion": 0}
	must(request(user.Secret, "POST", "/account/prompt", "bad-prompt", prompt), 403)
	must(request(admin.Secret, "POST", "/account/prompt", "public-prompt", prompt), 200)
	must(request(admin.Secret, "GET", "/account/prompt?subject=shared", "", nil), 200)
	must(request(user.Secret, "GET", "/account/prompt?subject=shared", "", nil), 403)
	must(request(user.Secret, "POST", "/admin/identities", "user-create", map[string]any{"Subject": "intruder", "Kind": "human"}), 403)
	must(request(user.Secret, "GET", "/admin/members", "", nil), 403)
	must(request(user.Secret, "POST", "/admin/credentials", "user-issue", input), 403)
	userMe := request(user.Secret, "GET", "/me", "", nil)
	must(userMe, 200)
	if !bytes.Contains(userMe.Body.Bytes(), []byte(`"CanAdmin":false`)) {
		t.Fatal("member admin flag")
	}
	must(request(admin.Secret, "POST", "/admin/credentials", "stale-agent-fields", map[string]any{"Subject": "agent", "InstanceID": "machine", "ExpiresAt": expires}), 400)
	agentInput := map[string]any{"Subject": "agent", "ExpiresAt": expires}
	agentResp := request(admin.Secret, "POST", "/admin/credentials", "issue-agent", agentInput)
	must(agentResp, 200)
	var agent capsecurity.Issued
	json.Unmarshal(agentResp.Body.Bytes(), &agent)
	replay := request(admin.Secret, "POST", "/admin/credentials", "issue-agent", agentInput)
	must(replay, 200)
	var repeated capsecurity.Issued
	json.Unmarshal(replay.Body.Bytes(), &repeated)
	if repeated.Secret != "" || repeated.ID != agent.ID {
		t.Fatal("replay redisclosed/reissued secret")
	}

	must(request(agent.Secret, "GET", "/admin/members", "", nil), 403)
	// Administrators can read the audit trail every command writes; nobody else can.
	auditResp := request(admin.Secret, "GET", "/admin/audit?limit=50", "", nil)
	must(auditResp, 200)
	var trail []record.Audit
	json.Unmarshal(auditResp.Body.Bytes(), &trail)
	found := false
	for _, a := range trail {
		if a.Operation == "identity.issue" && a.Outcome == "committed" && a.Subject == "admin" && !a.At.IsZero() {
			found = true
		}
	}
	if !found || len(trail) > 50 {
		t.Fatal("audit trail missing credential issue", len(trail))
	}
	must(request(user.Secret, "GET", "/admin/audit", "", nil), 403)
	must(request(agent.Secret, "GET", "/admin/audit", "", nil), 403)
	must(request(agent.Secret, "POST", "/admin/identities", "agent-create", map[string]any{"Subject": "intruder", "Kind": "human"}), 403)
	list := request(admin.Secret, "GET", "/admin/members", "", nil)
	must(list, 200)
	if !bytes.Contains(list.Body.Bytes(), []byte(`"Subject":"agent"`)) || bytes.Contains(list.Body.Bytes(), []byte(user.Secret)) || bytes.Contains(list.Body.Bytes(), []byte("Secret")) {
		t.Fatal("directory metadata or credential leak")
	}
	must(request(admin.Secret, "POST", "/admin/credentials/revoke", "revoke", map[string]any{"CredentialID": agent.ID}), 200)
	must(request(agent.Secret, "GET", "/me", "", nil), 401)
	must(request(admin.Secret, "POST", "/admin/members", "disable-user", map[string]any{"Subject": "user", "Role": "member", "Active": false}), 200)
	must(request(user.Secret, "GET", "/me", "", nil), 403)
	must(request(personal.Secret, "GET", "/me", "", nil), 403)
	must(request(admin.Secret, "POST", "/admin/credentials", "inactive-issue", input), 403)
	must(request(admin.Secret, "POST", "/admin/identities", "inactive-owner", map[string]any{"Subject": "other-agent", "Kind": "agent", "OwnerID": "user"}), 403)
	list = request(admin.Secret, "GET", "/admin/members", "", nil)
	must(list, 200)
	if !bytes.Contains(list.Body.Bytes(), []byte(`"Active":false`)) {
		t.Fatal("inactive member missing from management")
	}
	must(request(admin.Secret, "POST", "/admin/members", "self-disable", map[string]any{"Subject": "admin", "Role": "admin", "Active": false}), 403)
	must(request(admin.Secret, "POST", "/admin/members", "reactivate-user", map[string]any{"Subject": "user", "Role": "member", "Active": true}), 200)
	must(request(user.Secret, "GET", "/me", "", nil), 200)
	// Foreign principals are never enumerated in this administrator's tenant.
	principals, _ := build.GetByID[identity.Principals](graph, "sql")
	tx, _ := build.GetByID[unitofwork.Manager](graph, "sql")
	if e = tx.Do(ctx, func(ctx context.Context) error {
		return principals.CreatePrincipal(ctx, identity.Principal{Tenant: "other", ID: "foreign", Kind: "human"})
	}); e != nil {
		t.Fatal(e)
	}
	if e := sec.Recover(ctx, security.AdminInput{Tenant: "other", Subject: "foreign", Operator: "test", Reason: "isolation", Password: "ForeignPassword123!"}); e != nil {
		t.Fatal(e)
	}
	foreign, e := sec.Login(ctx, capsecurity.LoginInput{Tenant: "other", Username: "foreign", Password: "ForeignPassword123!"})
	if e != nil {
		t.Fatal(e)
	}
	foreignList := request(foreign.Secret, "GET", "/admin/members", "", nil)
	must(foreignList, 200)
	if bytes.Contains(foreignList.Body.Bytes(), []byte(`"Subject":"user"`)) {
		t.Fatal("cross tenant directory leak")
	}
}

func TestPasswordLoginCreationAndReset(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	overlay := filepath.Join(dir, "config.json")
	raw, _ := json.Marshal(map[string]any{"sql": map[string]any{"config": map[string]any{"dsn": filepath.Join(dir, "db")}}})
	if e := os.WriteFile(overlay, raw, 0600); e != nil {
		t.Fatal(e)
	}
	_, graph, e := config.BuildFiles(ctx, "../../../base.yaml", overlay)
	if e != nil {
		t.Fatal(e)
	}
	storage, _ := build.GetByID[lifecycle.Resource](graph, "sql")
	if e = storage.Open(ctx); e != nil {
		t.Fatal(e)
	}
	defer storage.Close(ctx)
	sec, _ := build.GetByID[*security.Service](graph, "security")
	if e := sec.Bootstrap(ctx, security.AdminInput{Tenant: "t", Subject: "admin", Operator: "test", Reason: "fixture", Password: "AdminPassword123!"}); e != nil {
		t.Fatal(e)
	}
	admin, e := sec.Login(ctx, capsecurity.LoginInput{Tenant: "t", Username: "admin", Password: "AdminPassword123!"})
	if e != nil {
		t.Fatal(e)
	}
	mux, _ := build.GetByID[http.Handler](graph, "http")
	request := func(method, path, key string, body any, token string, cookie *http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		b, _ := json.Marshal(body)
		r := httptest.NewRequest(method, "/v1"+path, bytes.NewReader(b))
		r.Header.Set("Origin", "http://127.0.0.1:8080")
		r.Header.Set("X-Taskloom-Request", "1")
		r.Header.Set("Idempotency-Key", key)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	must := func(w *httptest.ResponseRecorder, code int) {
		t.Helper()
		if w.Code != code {
			t.Fatalf("status %d, expected %d", w.Code, code)
		}
	}
	must(request("POST", "/session", "", nil, admin.Secret, nil), 400)
	login := func(username, password string) *httptest.ResponseRecorder {
		return request("POST", "/session", "", map[string]string{"Username": username, "Password": password}, "", nil)
	}
	must(login("admin", "wrong-password"), 401)
	logged := login("admin", "AdminPassword123!")
	must(logged, 200)
	if bytes.Contains(logged.Body.Bytes(), []byte("Secret")) {
		t.Fatal("password login returned a bearer secret")
	}
	adminCookie := logged.Result().Cookies()[0]
	if !adminCookie.HttpOnly || adminCookie.SameSite != http.SameSiteStrictMode {
		t.Fatal("unsafe session cookie")
	}
	userInput := map[string]string{"Subject": "alice", "Kind": "human", "Password": "AlicePassword123!"}
	must(request("POST", "/admin/identities", "alice", userInput, "", adminCookie), 200)
	must(request("POST", "/admin/identities", "alice", userInput, "", adminCookie), 200)
	userInput["Password"] = "differentPassword123!"
	must(request("POST", "/admin/identities", "alice", userInput, "", adminCookie), 409)
	userLogin := login("alice", "AlicePassword123!")
	must(userLogin, 200)
	userCookie := userLogin.Result().Cookies()[0]
	must(request("GET", "/admin/members", "", nil, "", userCookie), 403)
	must(request("POST", "/admin/users/password", "escalate", map[string]string{"Subject": "admin", "Password": "OtherPassword123!"}, "", userCookie), 403)
	must(request("POST", "/account/password", "wrong-current", map[string]string{"CurrentPassword": "wrong", "Password": "NewPassword123!"}, "", userCookie), 403)
	issuedResp := request("POST", "/admin/credentials", "alice-token", map[string]any{"Subject": "alice", "ExpiresAt": time.Now().Add(time.Hour)}, "", adminCookie)
	must(issuedResp, 200)
	var aliceToken capsecurity.Issued
	json.Unmarshal(issuedResp.Body.Bytes(), &aliceToken)
	must(request("POST", "/session", "", map[string]string{"Username": "alice", "Password": "AlicePassword123!"}, aliceToken.Secret, nil), 400)
	// Changing a password ends password-login sessions; issued credentials stay valid.
	must(request("POST", "/account/password", "change", map[string]string{"CurrentPassword": "AlicePassword123!", "Password": "NewPassword123!"}, "", userCookie), 200)
	must(request("GET", "/me", "", nil, "", userCookie), 401)
	must(request("GET", "/me", "", nil, aliceToken.Secret, nil), 200)
	must(login("alice", "AlicePassword123!"), 401)
	changed := login("alice", "NewPassword123!")
	must(changed, 200)
	newCookie := changed.Result().Cookies()[0]
	must(request("POST", "/admin/users/password", "reset", map[string]string{"Subject": "alice", "Password": "ResetPassword123!"}, "", adminCookie), 200)
	must(request("GET", "/me", "", nil, "", newCookie), 401)
	must(request("GET", "/me", "", nil, aliceToken.Secret, nil), 200)
	must(request("GET", "/me", "", nil, "", adminCookie), 200)
	must(login("alice", "NewPassword123!"), 401)
	reset := login("alice", "ResetPassword123!")
	must(reset, 200)
	resetCookie := reset.Result().Cookies()[0]
	must(request("DELETE", "/session", "", nil, "", resetCookie), 200)
	must(request("GET", "/me", "", nil, "", resetCookie), 401)
	must(request("POST", "/admin/members", "disable", map[string]any{"Subject": "alice", "Role": "member", "Active": false}, "", adminCookie), 200)
	must(login("alice", "ResetPassword123!"), 401)
	passwords, _ := build.GetByID[identity.Passwords](graph, "sql")
	hash, e := passwords.PasswordHash(ctx, "t", "alice")
	if e != nil || !strings.HasPrefix(hash, "pbkdf2-sha256$600000$") || strings.Contains(hash, "ResetPassword123!") {
		t.Fatal("password storage")
	}
	receipts, _ := build.GetByID[record.Receipts](graph, "sql")
	receipt, e := receipts.FindReceipt(ctx, record.RequestKey{Tenant: "t", Subject: "admin", Operation: "identity.create", Key: "alice"})
	if e != nil || bytes.Contains(receipt.Result, []byte("AlicePassword")) {
		t.Fatal("password receipt")
	}
	// IP-bounded login attempts, including malformed/incorrect passwords.
	limited := false
	for i := 0; i < 21; i++ {
		w := login("admin", "bad")
		if w.Code == 429 {
			limited = w.Header().Get("Retry-After") != ""
			break
		}
		must(w, 401)
	}
	if !limited {
		t.Fatal("login rate limit missing")
	}
}

func TestOwnAgentRoutes(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	overlay := filepath.Join(dir, "config.json")
	raw, _ := json.Marshal(map[string]any{"sql": map[string]any{"config": map[string]any{"dsn": filepath.Join(dir, "db")}}})
	if e := os.WriteFile(overlay, raw, 0600); e != nil {
		t.Fatal(e)
	}
	_, graph, e := config.BuildFiles(ctx, "../../../base.yaml", overlay)
	if e != nil {
		t.Fatal(e)
	}
	storage, _ := build.GetByID[lifecycle.Resource](graph, "sql")
	if e = storage.Open(ctx); e != nil {
		t.Fatal(e)
	}
	defer storage.Close(ctx)
	sec, _ := build.GetByID[*security.Service](graph, "security")
	if e := sec.Bootstrap(ctx, security.AdminInput{Tenant: "t", Subject: "admin", Operator: "test", Reason: "fixture", Password: "AdminPassword123!"}); e != nil {
		t.Fatal(e)
	}
	admin, e := sec.Login(ctx, capsecurity.LoginInput{Tenant: "t", Username: "admin", Password: "AdminPassword123!"})
	if e != nil {
		t.Fatal(e)
	}
	mux, _ := build.GetByID[http.Handler](graph, "http")
	request := func(token, method, path, key string, body any) *httptest.ResponseRecorder {
		t.Helper()
		b, _ := json.Marshal(body)
		r := httptest.NewRequest(method, "/v1"+path, bytes.NewReader(b))
		r.Header.Set("Origin", "http://127.0.0.1:8080")
		r.Header.Set("X-Taskloom-Request", "1")
		r.Header.Set("Idempotency-Key", key)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	must := func(w *httptest.ResponseRecorder, status int) {
		t.Helper()
		if w.Code != status {
			t.Fatalf("status %d expected %d: %s", w.Code, status, w.Body.String())
		}
	}
	for _, u := range []string{"alice", "bob"} {
		must(request(admin.Secret, "POST", "/admin/identities", "user-"+u, map[string]any{"Subject": u, "Kind": "human", "Password": "userPassword123!"}), 200)
	}
	alice, e := sec.Login(ctx, capsecurity.LoginInput{Tenant: "t", Username: "alice", Password: "userPassword123!"})
	if e != nil {
		t.Fatal(e)
	}
	bob, e := sec.Login(ctx, capsecurity.LoginInput{Tenant: "t", Username: "bob", Password: "userPassword123!"})
	if e != nil {
		t.Fatal(e)
	}
	create := func(token, key, name string) (string, *httptest.ResponseRecorder) {
		w := request(token, "POST", "/agents", key, map[string]any{"Name": name})
		var out struct{ Subject string }
		json.Unmarshal(w.Body.Bytes(), &out)
		return out.Subject, w
	}
	id, w := create(alice.Secret, "a-create", "helper")
	must(w, 200)
	if !regexp.MustCompile(`^agent-[0-9a-f]{12}$`).MatchString(id) {
		t.Fatal("generated id", id)
	}
	// Replaying the same key returns the same Agent.
	id2, w := create(alice.Secret, "a-create", "helper")
	must(w, 200)
	if id2 != id {
		t.Fatal("replay created another agent", id, id2)
	}
	list := request(alice.Secret, "GET", "/agents", "", nil)
	must(list, 200)
	if n := bytes.Count(list.Body.Bytes(), []byte(`"Subject":"agent-`)); n != 1 || !bytes.Contains(list.Body.Bytes(), []byte(id)) {
		t.Fatal("list", list.Body.String())
	}
	must(request(alice.Secret, "POST", "/account/description", "agent-desc", map[string]any{"Subject": id, "Description": "开发", "DescriptionVersion": 0}), 200)
	if data := request(alice.Secret, "GET", "/agents", "", nil).Body.Bytes(); !bytes.Contains(data, []byte(`"Description":"开发"`)) || !bytes.Contains(data, []byte(`"DescriptionVersion":1`)) {
		t.Fatal(string(data))
	}
	// Others see none of Alice's Agents.
	if l := request(bob.Secret, "GET", "/agents", "", nil); l.Code != 200 || bytes.Contains(l.Body.Bytes(), []byte(id)) {
		t.Fatal("bob list", l.Body.String())
	}

	expires := time.Now().Add(time.Hour)
	sessions := "/agents/" + id + "/sessions"
	must(request(alice.Secret, "POST", sessions, "no-login", struct{}{}), 403)
	personal, err := sec.IssueOwnCredential(ctx, alice.Secret, "personal", "alice", expires)
	if err != nil {
		t.Fatal(err)
	}
	open := request(personal.Secret, "POST", sessions, "open", struct{}{})
	must(open, 200)
	var lease capsecurity.Issued
	if json.Unmarshal(open.Body.Bytes(), &lease) != nil || lease.Secret == "" || lease.ID == "" {
		t.Fatal("missing lease")
	}
	must(request(lease.Secret, "GET", "/me", "", nil), 200)
	catalog := "/agents/runtimes"
	fixture := map[string]any{"Host": "host", "Runtime": "codex", "State": "ready", "Models": []string{"small"}}
	must(request(personal.Secret, "POST", catalog, "publish", fixture), 200)
	must(request(lease.Secret, "POST", catalog, "forbidden", fixture), 403)
	must(request(lease.Secret, "GET", catalog, "", nil), 403)
	mine := request(alice.Secret, "GET", catalog, "", nil)
	must(mine, 200)
	if !bytes.Contains(mine.Body.Bytes(), []byte("small")) || mine.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("catalog not visible to owner")
	}
	overview := request(alice.Secret, "GET", "/agents/overview", "", nil)
	must(overview, 200)
	tag := overview.Header().Get("ETag")
	if tag == "" || !bytes.Contains(overview.Body.Bytes(), []byte("small")) {
		t.Fatal("missing overview")
	}
	req := httptest.NewRequest("GET", "/v1/agents/overview", nil)
	req.Header.Set("Authorization", "Bearer "+alice.Secret)
	req.Header.Set("If-None-Match", tag)
	cached := httptest.NewRecorder()
	mux.ServeHTTP(cached, req)
	must(cached, 304)
	if cached.Body.Len() != 0 {
		t.Fatal("unexpected cached body")
	}
	other := request(bob.Secret, "GET", catalog, "", nil)
	must(other, 200)
	if bytes.Contains(other.Body.Bytes(), []byte("small")) {
		t.Fatal("catalog leaked")
	}
	renew := request(personal.Secret, "POST", sessions+"/"+lease.ID+"/renew", "renew", struct{}{})
	must(renew, 200)
	if bytes.Contains(renew.Body.Bytes(), []byte("Secret")) {
		t.Fatal("secret returned on renew")
	}
	must(request(lease.Secret, "POST", sessions, "no-chain", struct{}{}), 403)
	issueResp := request(alice.Secret, "POST", "/agents/"+id+"/credentials", "a-issue", map[string]any{"ExpiresAt": expires})
	must(issueResp, 200)
	var issued capsecurity.Issued
	json.Unmarshal(issueResp.Body.Bytes(), &issued)
	if issued.Secret == "" {
		t.Fatal("no secret")
	}
	role := map[string]any{"Subject": id, "Prompt": " private-role ", "PromptVersion": 0}
	must(request(alice.Secret, "POST", "/account/prompt", "role", role), 200)
	must(request(alice.Secret, "POST", "/account/prompt", "role", role), 200)
	must(request(alice.Secret, "POST", "/account/prompt", "stale-role", role), 409)
	must(request(bob.Secret, "POST", "/account/prompt", "other-role", role), 403)
	must(request(issued.Secret, "POST", "/account/prompt", "self-role", role), 403)
	path := "/account/prompt?subject=" + id
	must(request(bob.Secret, "GET", path, "", nil), 403)
	for _, r := range []*httptest.ResponseRecorder{request(alice.Secret, "GET", path, "", nil), request(issued.Secret, "GET", "/me", "", nil)} {
		must(r, 200)
		if !bytes.Contains(r.Body.Bytes(), []byte(`"Prompt":"private-role"`)) || !bytes.Contains(r.Body.Bytes(), []byte(`"PromptVersion":1`)) {
			t.Fatal(r.Body.String())
		}
	}
	if bytes.Contains(request(bob.Secret, "GET", "/people", "", nil).Body.Bytes(), []byte("private-role")) {
		t.Fatal("private prompt leaked")
	}
	agentMe := request(issued.Secret, "GET", "/me", "", nil)
	must(agentMe, 200)
	if !bytes.Contains(agentMe.Body.Bytes(), []byte(id)) {
		t.Fatal("agent identity", agentMe.Body.String())
	}
	// Agents cannot manage anything, themselves included.
	must(request(issued.Secret, "POST", "/agents", "ag-create", map[string]any{"Name": "x"}), 403)
	must(request(issued.Secret, "POST", "/agents/"+id+"/credentials", "ag-issue", map[string]any{"ExpiresAt": expires}), 403)
	must(request(issued.Secret, "POST", "/agents/"+id+"/active", "ag-active", map[string]any{"Active": false}), 403)
	must(request(issued.Secret, "POST", "/agents/"+id+"/rename", "ag-rename", map[string]any{"Name": "x"}), 403)
	must(request(issued.Secret, "POST", "/agents/"+id+"/credentials/revoke", "ag-revoke", map[string]any{}), 403)

	// Bob cannot touch Alice's Agent, nor a person.
	for i, path := range []string{"/agents/" + id + "/credentials", "/agents/alice/credentials"} {
		must(request(bob.Secret, "POST", path, "b-issue"+string(rune('0'+i)), map[string]any{"ExpiresAt": expires}), 403)
	}
	must(request(bob.Secret, "POST", "/agents/"+id+"/credentials/revoke", "b-revoke", map[string]any{}), 403)
	must(request(bob.Secret, "POST", "/agents/"+id+"/active", "b-active", map[string]any{"Active": false}), 403)
	must(request(bob.Secret, "POST", "/agents/"+id+"/rename", "b-rename", map[string]any{"Name": "mine"}), 403)
	must(request(bob.Secret, "POST", "/agents/alice/rename", "b-rename-human", map[string]any{"Name": "mine"}), 403)
	// The admin credential routes are not captured by /agents.
	must(request(alice.Secret, "POST", "/admin/credentials", "alice-admin", map[string]any{"Subject": id, "ExpiresAt": expires}), 403)
	must(request(alice.Secret, "POST", "/admin/credentials/revoke", "alice-admin-revoke", map[string]any{"CredentialID": issued.ID}), 403)

	must(request(alice.Secret, "POST", "/agents/"+id+"/rename", "a-rename", map[string]any{"Name": "renamed"}), 200)
	if l := request(alice.Secret, "GET", "/agents", "", nil); !bytes.Contains(l.Body.Bytes(), []byte("renamed")) {
		t.Fatal("rename", l.Body.String())
	}
	must(request(alice.Secret, "POST", "/agents/"+id+"/active", "a-off", map[string]any{"Active": false}), 200)
	if l := request(alice.Secret, "GET", "/agents", "", nil); !bytes.Contains(l.Body.Bytes(), []byte(`"Active":false`)) {
		t.Fatal("inactive", l.Body.String())
	}
	must(request(alice.Secret, "POST", "/agents/"+id+"/active", "a-on", map[string]any{"Active": true}), 200)
	must(request(alice.Secret, "POST", "/agents/"+id+"/credentials/revoke", "a-revoke", map[string]any{}), 200)
	must(request(issued.Secret, "GET", "/me", "", nil), 401)

	// Rename is Agent-only: a person is refused, admin included.
	must(request(alice.Secret, "POST", "/agents/alice/rename", "a-rename-self", map[string]any{"Name": "me"}), 403)
	must(request(admin.Secret, "POST", "/agents/bob/rename", "admin-rename-human", map[string]any{"Name": "me"}), 403)
	must(request(admin.Secret, "POST", "/agents/"+id+"/rename", "admin-rename-agent", map[string]any{"Name": "by admin"}), 200)

	// Free-form Agent IDs that contain another route's keyword still reach /agents.
	for _, bot := range []string{"projects-bot", "tags-bot"} {
		must(request(admin.Secret, "POST", "/admin/identities", "mk-"+bot, map[string]any{"Subject": bot, "Kind": "agent", "OwnerID": "alice"}), 200)
		base := "/agents/" + bot
		must(request(alice.Secret, "POST", base+"/rename", bot+"-rn", map[string]any{"Name": "named-" + bot}), 200)
		must(request(alice.Secret, "POST", base+"/active", bot+"-off", map[string]any{"Active": false}), 200)
		must(request(alice.Secret, "POST", base+"/active", bot+"-on", map[string]any{"Active": true}), 200)
		must(request(alice.Secret, "POST", base+"/credentials", bot+"-is", map[string]any{"ExpiresAt": expires}), 200)
		must(request(alice.Secret, "POST", base+"/credentials/revoke", bot+"-rv", map[string]any{}), 200)
		must(request(bob.Secret, "POST", base+"/rename", bot+"-b", map[string]any{"Name": "x"}), 403)
	}
	// Deactivate the fixtures so they do not count toward the limit below.
	must(request(alice.Secret, "POST", "/agents/projects-bot/active", "pb-off", map[string]any{"Active": false}), 200)
	must(request(alice.Secret, "POST", "/agents/tags-bot/active", "tb-off", map[string]any{"Active": false}), 200)

	// Limit: ten active Agents per owner; disabling one frees a slot.
	ids := []string{id}
	for i := 1; i < 10; i++ {
		s, w := create(alice.Secret, "fill"+string(rune('a'+i)), "n"+string(rune('a'+i)))
		must(w, 200)
		ids = append(ids, s)
	}
	_, w = create(alice.Secret, "eleventh", "n")
	must(w, 409)
	must(request(alice.Secret, "POST", "/agents/"+ids[1]+"/active", "free", map[string]any{"Active": false}), 200)
	_, w = create(alice.Secret, "inactive-name", " NB ")
	must(w, 409)
	_, w = create(alice.Secret, "eleventh-retry", "n")
	must(w, 200)
}

func TestAccountCredentialRoutes(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	overlay := filepath.Join(dir, "config.json")
	raw, _ := json.Marshal(map[string]any{"sql": map[string]any{"config": map[string]any{"dsn": filepath.Join(dir, "db")}}})
	if e := os.WriteFile(overlay, raw, 0600); e != nil {
		t.Fatal(e)
	}
	_, graph, e := config.BuildFiles(ctx, "../../../base.yaml", overlay)
	if e != nil {
		t.Fatal(e)
	}
	storage, _ := build.GetByID[lifecycle.Resource](graph, "sql")
	if e = storage.Open(ctx); e != nil {
		t.Fatal(e)
	}
	defer storage.Close(ctx)
	sec, _ := build.GetByID[*security.Service](graph, "security")
	if e := sec.Bootstrap(ctx, security.AdminInput{Tenant: "t", Subject: "admin", Operator: "test", Reason: "fixture", Password: "AdminPassword123!"}); e != nil {
		t.Fatal(e)
	}
	admin, e := sec.Login(ctx, capsecurity.LoginInput{Tenant: "t", Username: "admin", Password: "AdminPassword123!"})
	if e != nil {
		t.Fatal(e)
	}
	mux, _ := build.GetByID[http.Handler](graph, "http")
	request := func(token, method, path, key string, body any) *httptest.ResponseRecorder {
		t.Helper()
		b, _ := json.Marshal(body)
		r := httptest.NewRequest(method, "/v1"+path, bytes.NewReader(b))
		r.Header.Set("Origin", "http://127.0.0.1:8080")
		r.Header.Set("X-Taskloom-Request", "1")
		r.Header.Set("Idempotency-Key", key)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	must := func(w *httptest.ResponseRecorder, status int) {
		t.Helper()
		if w.Code != status {
			t.Fatalf("status %d expected %d: %s", w.Code, status, w.Body.String())
		}
	}
	must(request(admin.Secret, "POST", "/admin/identities", "user-alice", map[string]any{"Subject": "alice", "Kind": "human", "Password": "userPassword123!"}), 200)
	alice, e := sec.Login(ctx, capsecurity.LoginInput{Tenant: "t", Username: "alice", Password: "userPassword123!"})
	if e != nil {
		t.Fatal(e)
	}
	expires := time.Now().Add(time.Hour)
	issue := func(token, key string) capsecurity.Issued {
		w := request(token, "POST", "/account/credential", key, map[string]any{"ExpiresAt": expires})
		must(w, 200)
		var out capsecurity.Issued
		json.Unmarshal(w.Body.Bytes(), &out)
		if out.Secret == "" {
			t.Fatal("no secret")
		}
		return out
	}
	a := issue(alice.Secret, "c1")
	must(request(a.Secret, "GET", "/me", "", nil), 200)
	b := issue(alice.Secret, "c2")
	must(request(a.Secret, "GET", "/me", "", nil), 401)
	must(request(b.Secret, "GET", "/me", "", nil), 200)
	must(request(alice.Secret, "GET", "/me", "", nil), 200)
	// A person may also reissue with their own issued credential.
	c := issue(b.Secret, "c3")
	must(request(b.Secret, "GET", "/me", "", nil), 401)
	must(request(alice.Secret, "POST", "/account/credential/revoke", "r1", map[string]any{}), 200)
	must(request(c.Secret, "GET", "/me", "", nil), 401)
	must(request(alice.Secret, "GET", "/me", "", nil), 200)

	// Agents are refused on both routes.
	w := request(alice.Secret, "POST", "/agents", "mk", map[string]any{"Name": "bot"})
	must(w, 200)
	var ag struct{ Subject string }
	json.Unmarshal(w.Body.Bytes(), &ag)
	wi := request(alice.Secret, "POST", "/agents/"+ag.Subject+"/credentials", "ai", map[string]any{"ExpiresAt": expires})
	must(wi, 200)
	var agent capsecurity.Issued
	json.Unmarshal(wi.Body.Bytes(), &agent)
	must(request(agent.Secret, "POST", "/account/credential", "ag1", map[string]any{"ExpiresAt": expires}), 403)
	must(request(agent.Secret, "POST", "/account/credential/revoke", "ag2", map[string]any{}), 403)
	must(request(agent.Secret, "GET", "/me", "", nil), 200)
}
