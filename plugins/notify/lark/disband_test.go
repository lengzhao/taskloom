package lark

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lengzhao/taskloom/cap/directory"
)

type chatViewer struct{ v directory.Viewer }

func (a *chatViewer) Viewer(context.Context, string) (directory.Viewer, error) { return a.v, nil }

func TestDisbandProjectChat(t *testing.T) {
	e := newTopicEnv(t)
	e.w.addTask("t1", "p1", 0)
	e.w.addTask("t2", "p1", 0)
	n := e.notifier(t, true, stubEvents{})
	mustTopic(t, n, "t1")
	a := &chatViewer{}
	n.d.Viewer = a
	n.c.CallbackMode = "websocket"
	mux := http.NewServeMux()
	for _, r := range n.Routes() {
		mux.Handle(r.Method+" "+r.Path, r.Handler)
	}
	check := func(method, match string, want int) {
		t.Helper()
		r := httptest.NewRequest(method, "/admin/lark/projects/p1/chat", nil)
		r.Header.Set("Idempotency-Key", "test")
		r.Header.Set("If-Match", match)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("status %d want %d: %s", w.Code, want, w.Body)
		}
	}
	const id = `"oc_1"`
	for _, v := range []directory.Viewer{{Kind: "human", Tenant: "t"}, {Kind: "agent", Tenant: "t", CanAdmin: true}, {Kind: "human", Tenant: "other", CanAdmin: true}} {
		a.v = v
		check("DELETE", id, 403)
	}
	a.v = directory.Viewer{Kind: "human", Tenant: "t", CanAdmin: true}
	check("GET", "", 200)
	check("HEAD", id, 200)
	check("DELETE", "", 400)
	check("DELETE", `"other"`, 409)
	e.f.setFail(func(feishuCall, int) int { return 123 })
	check("DELETE", id, 502)
	if e.st.chats["p1"].ChatID != "oc_1" {
		t.Fatal("lost binding on refusal")
	}
	e.f.setFail(nil)
	check("DELETE", id, 204)
	check("DELETE", id, 204)
	mustTopic(t, n, "t1")
	mustTopic(t, n, "t2")
	if got := e.f.ops("disband"); len(got) != 2 || got[1].Target != "oc_1" {
		t.Fatalf("disband: %+v", got)
	}
	if len(e.f.ops("create")) != 1 || len(e.f.ops("send")) != 1 || e.st.chats["p1"].ChatID != "" {
		t.Fatal("disbanded chat reused")
	}
}
