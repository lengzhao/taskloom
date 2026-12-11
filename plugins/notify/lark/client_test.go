package lark

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestClientSendsAndUpdatesWithCachedToken(t *testing.T) {
	var tokens, sends, updates atomic.Int32
	var sendBody, updateBody map[string]any
	var sendQuery string
	mux := http.NewServeMux()
	mux.HandleFunc("/open-apis/auth/v3/tenant_access_token/internal", func(w http.ResponseWriter, r *http.Request) {
		tokens.Add(1)
		var b map[string]string
		_ = json.NewDecoder(r.Body).Decode(&b)
		if b["app_id"] != "app" || b["app_secret"] != "sec" {
			t.Errorf("token body = %v", b)
		}
		_, _ = w.Write([]byte(`{"code":0,"tenant_access_token":"tok","expire":7200}`))
	})
	mux.HandleFunc("/open-apis/im/v1/messages", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("auth = %q", r.Header.Get("Authorization"))
		}
		n := sends.Add(1)
		sendQuery = r.URL.RawQuery
		_ = json.NewDecoder(r.Body).Decode(&sendBody)
		if n == 3 {
			_, _ = w.Write([]byte(`{"code":230013,"msg":"no permission"}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":0,"data":{"message_id":"om_1"}}`))
	})
	mux.HandleFunc("/open-apis/im/v1/messages/om_1", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch || r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("update %s auth=%q", r.Method, r.Header.Get("Authorization"))
		}
		updates.Add(1)
		_ = json.NewDecoder(r.Body).Decode(&updateBody)
		_, _ = w.Write([]byte(`{"code":0}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := newClient(srv.URL, "app", "sec", "user_id", srv.Client())
	ctx := context.Background()
	id, err := c.send(ctx, "u1", []byte(`{"a":1}`))
	if err != nil || id != "om_1" {
		t.Fatalf("send = %q, %v", id, err)
	}
	if _, err := c.send(ctx, "u1", []byte(`{"a":1}`)); err != nil {
		t.Fatal(err)
	}
	if tokens.Load() != 1 {
		t.Fatalf("token fetched %d times", tokens.Load())
	}
	if sendQuery != "receive_id_type=user_id" || sendBody["receive_id"] != "u1" || sendBody["msg_type"] != "interactive" || sendBody["content"] != `{"a":1}` {
		t.Fatalf("send request = %s %v", sendQuery, sendBody)
	}
	if err := c.update(ctx, "om_1", []byte(`{"b":2}`)); err != nil {
		t.Fatal(err)
	}
	if updateBody["content"] != `{"b":2}` {
		t.Fatalf("update body = %v", updateBody)
	}
	_, err = c.send(ctx, "u1", []byte(`{}`))
	if err == nil || !strings.Contains(err.Error(), "230013") {
		t.Fatalf("expected code error, got %v", err)
	}
}

func TestClientRefreshesExpiredToken(t *testing.T) {
	var tokens atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/internal") {
			tokens.Add(1)
			_, _ = w.Write([]byte(`{"code":0,"tenant_access_token":"tok","expire":7200}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":0,"data":{"message_id":"m"}}`))
	}))
	defer srv.Close()
	c := newClient(srv.URL, "a", "s", "user_id", srv.Client())
	now := time.Unix(1000, 0)
	c.now = func() time.Time { return now }
	_, _ = c.send(context.Background(), "u", []byte(`{}`))
	now = now.Add(7200*time.Second - 6*time.Minute)
	_, _ = c.send(context.Background(), "u", []byte(`{}`))
	if tokens.Load() != 1 {
		t.Fatalf("refreshed too early: %d", tokens.Load())
	}
	now = now.Add(2 * time.Minute)
	_, _ = c.send(context.Background(), "u", []byte(`{}`))
	if tokens.Load() != 2 {
		t.Fatalf("not refreshed within 5 minutes of expiry: %d", tokens.Load())
	}
}

func TestConfigValidate(t *testing.T) {
	ok := Config{Tenant: "t", Provider: "lark", AppID: "a", AppSecret: "s", EncryptKey: "k", AppURL: "https://x/v1/app"}
	ok.SetDefaults()
	if ok.APIBase != "https://open.feishu.cn" || ok.PollSeconds != 3 || ok.CallbackMode != "http" {
		t.Fatalf("defaults = %+v", ok)
	}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	mut := func(f func(*Config)) error { c := ok; f(&c); return c.Validate() }
	cases := map[string]func(*Config){
		"tenant":   func(c *Config) { c.Tenant = "" },
		"provider": func(c *Config) { c.Provider = "Lark!" },
		"appid":    func(c *Config) { c.AppID = "" },
		"secret":   func(c *Config) { c.AppSecret = "" },
		"key":      func(c *Config) { c.EncryptKey = "" },
		"apibase":  func(c *Config) { c.APIBase = "http://open.feishu.cn" },
		"appurl":   func(c *Config) { c.AppURL = "http://x/app" },
		"poll0":    func(c *Config) { c.PollSeconds = 0 },
		"poll61":   func(c *Config) { c.PollSeconds = 61 },
		"mode":     func(c *Config) { c.CallbackMode = "grpc" },
	}
	for name, f := range cases {
		if mut(f) == nil {
			t.Errorf("%s: expected error", name)
		}
	}
	if err := mut(func(c *Config) { c.CallbackMode = "websocket"; c.EncryptKey = "" }); err != nil {
		t.Errorf("websocket without encryptKey rejected: %v", err)
	}
	if err := mut(func(c *Config) { c.CallbackMode = "grpc" }); err == nil ||
		err.Error() != "notify/lark: callbackMode must be http or websocket" {
		t.Errorf("bad callbackMode error = %v", err)
	}
	if err := mut(func(c *Config) { c.APIBase = "http://127.0.0.1:8080"; c.AppURL = "http://localhost:3000/app" }); err != nil {
		t.Errorf("loopback http rejected: %v", err)
	}
}

// Feishu rejecting the cached tenant token (revoked, rotated secret) drops it,
// so the next call fetches a new one instead of failing until it expires.
func TestClientDropsInvalidToken(t *testing.T) {
	for _, code := range []int{99991663, 99991664, 99991668} {
		var tokens, sends atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/internal") {
				n := tokens.Add(1)
				_, _ = fmt.Fprintf(w, `{"code":0,"tenant_access_token":"tok%d","expire":7200}`, n)
				return
			}
			if sends.Add(1) == 1 {
				_, _ = fmt.Fprintf(w, `{"code":%d,"msg":"invalid access token"}`, code)
				return
			}
			if r.Header.Get("Authorization") != "Bearer tok2" {
				t.Errorf("%d: stale token %q", code, r.Header.Get("Authorization"))
			}
			_, _ = w.Write([]byte(`{"code":0,"data":{"message_id":"m"}}`))
		}))
		c := newClient(srv.URL, "a", "s", "user_id", srv.Client())
		if _, err := c.send(context.Background(), "u", []byte(`{}`)); err == nil {
			t.Fatalf("%d: rejected send succeeded", code)
		}
		if err := c.update(context.Background(), "om", []byte(`{}`)); err != nil {
			t.Fatalf("%d: next call: %v", code, err)
		}
		if tokens.Load() != 2 {
			t.Fatalf("%d: token fetched %d times", code, tokens.Load())
		}
		srv.Close()
	}
}

func TestClientChatAndThreadCalls(t *testing.T) {
	type rec struct {
		method, path, query string
		body                map[string]any
	}
	var got []rec
	mux := http.NewServeMux()
	mux.HandleFunc("/open-apis/auth/v3/tenant_access_token/internal", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"tenant_access_token":"tok","expire":7200}`))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("auth = %q", r.Header.Get("Authorization"))
		}
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		got = append(got, rec{r.Method, r.URL.Path, r.URL.RawQuery, b})
		switch {
		case r.URL.Path == "/open-apis/im/v1/chats" && r.Method == http.MethodPost:
			if b["name"] == "bad" {
				_, _ = w.Write([]byte(`{"code":232009,"msg":"nope"}`))
				return
			}
			_, _ = w.Write([]byte(`{"code":0,"data":{"chat_id":"oc_1"}}`))
		case strings.HasSuffix(r.URL.Path, "/reply"):
			_, _ = w.Write([]byte(`{"code":0,"data":{"message_id":"om_r"}}`))
		case r.URL.Path == "/open-apis/im/v1/messages":
			_, _ = w.Write([]byte(`{"code":0,"data":{"message_id":"om_s"}}`))
		default:
			_, _ = w.Write([]byte(`{"code":0}`))
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := newClient(srv.URL, "app", "sec", "user_id", srv.Client())
	ctx := context.Background()

	if id, err := c.createChat(ctx, "proj", "desc", []string{"u1", "u2"}); err != nil || id != "oc_1" {
		t.Fatalf("createChat = %q, %v", id, err)
	}
	if err := c.addMembers(ctx, "oc_1", []string{"u3"}); err != nil {
		t.Fatal(err)
	}
	if err := c.removeMembers(ctx, "oc_1", []string{"u3"}); err != nil {
		t.Fatal(err)
	}
	if err := c.renameChat(ctx, "oc_1", "new"); err != nil {
		t.Fatal(err)
	}
	if id, err := c.sendToChat(ctx, "oc_1", "interactive", []byte(`{"a":1}`)); err != nil || id != "om_s" {
		t.Fatalf("sendToChat = %q, %v", id, err)
	}
	if id, err := c.replyInThread(ctx, "om_s", "interactive", []byte(`{"b":2}`)); err != nil || id != "om_r" {
		t.Fatalf("replyInThread = %q, %v", id, err)
	}
	if len(got) != 6 {
		t.Fatalf("requests = %d", len(got))
	}
	ids := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	chk := func(i int, method, path, query string) rec {
		r := got[i]
		if r.method != method || r.path != path || r.query != query {
			t.Errorf("req %d = %s %s ?%s, want %s %s ?%s", i, r.method, r.path, r.query, method, path, query)
		}
		return r
	}
	r := chk(0, "POST", "/open-apis/im/v1/chats", "user_id_type=user_id")
	if r.body["group_message_type"] != "thread" || r.body["chat_mode"] != "group" || r.body["name"] != "proj" ||
		r.body["description"] != "desc" || ids(r.body["user_id_list"]) != `["u1","u2"]` {
		t.Errorf("createChat body = %v", r.body)
	}
	r = chk(1, "POST", "/open-apis/im/v1/chats/oc_1/members", "member_id_type=user_id")
	if ids(r.body["id_list"]) != `["u3"]` {
		t.Errorf("addMembers body = %v", r.body)
	}
	r = chk(2, "DELETE", "/open-apis/im/v1/chats/oc_1/members", "member_id_type=user_id")
	if ids(r.body["id_list"]) != `["u3"]` {
		t.Errorf("removeMembers body = %v", r.body)
	}
	r = chk(3, "PUT", "/open-apis/im/v1/chats/oc_1", "")
	if r.body["name"] != "new" {
		t.Errorf("renameChat body = %v", r.body)
	}
	r = chk(4, "POST", "/open-apis/im/v1/messages", "receive_id_type=chat_id")
	if r.body["receive_id"] != "oc_1" || r.body["msg_type"] != "interactive" || r.body["content"] != `{"a":1}` {
		t.Errorf("sendToChat body = %v", r.body)
	}
	r = chk(5, "POST", "/open-apis/im/v1/messages/om_s/reply", "")
	if r.body["reply_in_thread"] != true || r.body["msg_type"] != "interactive" || r.body["content"] != `{"b":2}` {
		t.Errorf("replyInThread body = %v", r.body)
	}

	if _, err := c.createChat(ctx, "bad", "", nil); err == nil || !strings.Contains(err.Error(), "232009") {
		t.Fatalf("expected code error, got %v", err)
	}
}

// Topics needs the two read-only facts; without Topics they stay optional.
func TestNewTopicsRequiresReaders(t *testing.T) {
	c := Config{Tenant: "t", Provider: "lark", AppID: "a", AppSecret: "s", EncryptKey: "k",
		AppURL: "http://127.0.0.1:8080/", Topics: true}
	d := Deps{Events: stubEvents{}, Vouch: stubVouch{}, Members: stubMembers{}, Tasks: stubTasks{},
		Queries: stubQueries{}, Store: &memStore{}, Executions: nopExec{}, Reviews: nopReview{}, Questions: nopQuestion{}}
	if _, err := New(c, d); err == nil {
		t.Fatal("topics without projects/commits accepted")
	}
	c.Topics = false
	if _, err := New(c, d); err != nil {
		t.Fatalf("topics off: %v", err)
	}
}
