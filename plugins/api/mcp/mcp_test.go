package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lengzhao/pluginkit/build"
	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/lifecycle"
	capsecurity "github.com/lengzhao/taskloom/cap/security"
	_ "github.com/lengzhao/taskloom/plugins"
	"github.com/lengzhao/taskloom/plugins/internal/testproject"
	"github.com/lengzhao/taskloom/plugins/security"
	"github.com/lengzhao/taskloom/runtime/config"
)

// fixture serves the real default graph's API modules, with an owner and an
// agent holding its business credential.
type fixture struct {
	t            *testing.T
	srv          *httptest.Server
	owner, agent string
	security     *security.Service
	session      string
	seq          int
}

func setup(t *testing.T) *fixture { return setupPolicy(t, "any") }

func setupPolicy(t *testing.T, policy string) *fixture {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	overlay := filepath.Join(dir, "config.yaml")
	raw, _ := json.Marshal(map[string]any{
		"task-commands": map[string]any{"config": map[string]string{"agentAssign": policy}},
		"directory":     map[string]any{"config": map[string]any{"agentDescriptions": map[string]any{"t": map[string]string{"agent": "测试与回归", "owner": "不能用于人"}, "other": map[string]string{"agent": "跨租户"}}}},
		"sql":           map[string]any{"config": map[string]any{"dsn": filepath.Join(dir, "db")}}, "blobs": map[string]any{"config": map[string]any{"dir": filepath.Join(dir, "files")}}})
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
	t.Cleanup(func() { storage.Close(ctx) })
	blobs, _ := build.GetByID[lifecycle.Resource](graph, "blobs")
	if e = blobs.Open(ctx); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { blobs.Close(ctx) })
	// The real transport: routes, prefix and the shared request envelope.
	testproject.Seed(t, graph, "private", "owner")
	testproject.Seed(t, graph, "shared", "owner", "agent")
	mux, _ := build.GetByID[http.Handler](graph, "http")
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	sec, _ := build.GetByID[*security.Service](graph, "security")
	if e := sec.Bootstrap(ctx, security.AdminInput{Tenant: "t", Subject: "owner", Operator: "test", Reason: "fixture", Password: "AdminPassword123!"}); e != nil {
		t.Fatal(e)
	}
	issued, e := sec.Login(ctx, capsecurity.LoginInput{Tenant: "t", Username: "owner", Password: "AdminPassword123!"})
	if e != nil {
		t.Fatal(e)
	}
	f := &fixture{t: t, srv: srv, owner: issued.Secret, security: sec}
	if e = sec.Create(ctx, f.owner, "agent", identity.Principal{Tenant: "t", ID: "agent", Kind: "agent", OwnerID: "owner"}); e != nil {
		t.Fatal(e)
	}
	agent, e := sec.Issue(ctx, f.owner, "business", capsecurity.IssueInput{Tenant: "t", Subject: "agent", ExpiresAt: time.Now().Add(time.Hour)})
	if e != nil {
		t.Fatal(e)
	}
	f.agent = agent.Secret
	return f
}

func (f *fixture) post(path, token string, body any, header map[string]string) *http.Response {
	f.t.Helper()
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", f.srv.URL+"/v1"+path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, e := http.DefaultClient.Do(req)
	if e != nil {
		f.t.Fatal(e)
	}
	return resp
}

// ownerCall uses the shared HTTP API as the human owner.
func (f *fixture) ownerCall(method, path string, body, out any) {
	f.t.Helper()
	f.seq++
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, f.srv.URL+"/v1"+path, bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+f.owner)
	req.Header.Set("Idempotency-Key", fmt.Sprintf("owner-%d", f.seq))
	resp, e := http.DefaultClient.Do(req)
	if e != nil {
		f.t.Fatal(e)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		f.t.Fatal(method, path, resp.StatusCode, string(b))
	}
	if out != nil {
		_ = json.Unmarshal(b, out)
	}
}

// rpc posts one JSON-RPC request to /v1/mcp as the agent.
func (f *fixture) rpc(method string, params any) map[string]any {
	f.t.Helper()
	f.seq++
	return f.rpcID(f.seq, method, params)
}

// rpcID sends a request with a given JSON-RPC id, as a client resending it does.
func (f *fixture) rpcID(id int, method string, params any) map[string]any {
	f.t.Helper()
	resp := f.post("/mcp", f.agent, map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}, map[string]string{"Mcp-Session-Id": f.session, "Accept": "application/json, text/event-stream"})
	defer resp.Body.Close()
	if s := resp.Header.Get("Mcp-Session-Id"); s != "" {
		f.session = s
	}
	var out map[string]any
	if e := json.NewDecoder(resp.Body).Decode(&out); e != nil {
		f.t.Fatal(method, resp.StatusCode, e)
	}
	if out["error"] != nil {
		f.t.Fatal(method, out["error"])
	}
	return out["result"].(map[string]any)
}

func (f *fixture) tool(name string, args any) (string, bool) {
	f.t.Helper()
	r := f.rpc("tools/call", map[string]any{"name": name, "arguments": args})
	text := r["content"].([]any)[0].(map[string]any)["text"].(string)
	isErr, _ := r["isError"].(bool)
	return text, isErr
}

func (f *fixture) ok(name string, args any) map[string]any {
	f.t.Helper()
	text, isErr := f.tool(name, args)
	if isErr {
		f.t.Fatalf("%s failed: %s", name, text)
	}
	var out map[string]any
	if json.Unmarshal([]byte(text), &out) != nil {
		return map[string]any{"text": text}
	}
	return out
}

type snapshot struct {
	Position struct {
	}
	NextActor string
	Execution *struct {
		Status     string
		ProgressAt time.Time
	}
	Questions []struct {
		ID, Recommended string
		Options         []string
	}
}

func TestAgentWorksATaskThroughMCP(t *testing.T) {
	f := setup(t)
	init := f.rpc("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test"}})
	if init["protocolVersion"] != "2025-06-18" || !strings.Contains(init["instructions"].(string), "submit_result") || f.session == "" {
		t.Fatal("initialize", init, f.session)
	}
	if n := len(f.rpc("tools/list", nil)["tools"].([]any)); n != 21 {
		t.Fatal("tools", n)
	}

	var created struct{ Task struct{ ID string } }
	f.ownerCall("POST", "/tasks", map[string]string{"ProjectID": "private", "Title": "导出报表", "Goal": "导出订单", "Criteria": "包含全部订单"}, &created)
	id := created.Task.ID
	var w snapshot
	f.ownerCall("GET", "/tasks/"+id, nil, &w)
	f.ownerCall("POST", "/tasks/"+id+"/assign", map[string]any{"Subject": "agent"}, nil)

	if text, _ := f.tool("inbox", nil); !strings.Contains(text, id) {
		t.Fatal("inbox misses assigned task", text)
	}
	task := f.ok("read_task", map[string]string{"task_id": id})
	if task["goal"] != "导出订单" || !task["can"].(map[string]any)["start_work"].(bool) {
		t.Fatal("read_task", task)
	}
	stale := task["basis"].(string)
	started := f.ok("start_work", map[string]string{"task_id": id, "basis": stale})
	if text, isErr := f.tool("start_work", map[string]string{"task_id": id, "basis": stale + "x"}); !isErr || !strings.Contains(text, "basis") {
		t.Fatal("corrupt basis accepted", text)
	}
	if text, isErr := f.tool("start_work", map[string]string{"task_id": id, "basis": started["basis"].(string)}); !isErr || !strings.Contains(text, "read_task") {
		t.Fatal("duplicate claim not explained", text)
	}

	// A message is progress the owner can see. Resending the same request is
	// idempotent; a new call with the same text is a new report.
	var before snapshot
	f.ownerCall("GET", "/tasks/"+id, nil, &before)
	time.Sleep(5 * time.Millisecond)
	msg := map[string]any{"name": "post_message", "arguments": map[string]string{"task_id": id, "text": "开始拉取数据"}}
	f.seq++
	text := func(r map[string]any) string { return r["content"].([]any)[0].(map[string]any)["text"].(string) }
	first := text(f.rpcID(f.seq, "tools/call", msg))
	if again := text(f.rpcID(f.seq, "tools/call", msg)); again != first {
		t.Fatal("resent message was not idempotent", first, again)
	}
	if next := f.ok("post_message", map[string]string{"task_id": id, "text": "开始拉取数据"})["text"]; next == first {
		t.Fatal("a repeated progress report was swallowed", next)
	}
	var after snapshot
	f.ownerCall("GET", "/tasks/"+id, nil, &after)
	if !after.Execution.ProgressAt.After(before.Execution.ProgressAt) {
		t.Fatal("message not recorded as progress")
	}
	if task = f.ok("read_task", map[string]string{"task_id": id}); task["execution"].(map[string]any)["last_progress_at"] == nil {
		t.Fatal("agent cannot see its last progress", task["execution"])
	}
	// The directory gives the agent whom it may ask; paging returns next only when more follow.
	people, _ := json.Marshal(f.ok("list_people", map[string]string{"kind": "human"}))
	if !strings.Contains(string(people), `"subject":"owner"`) || strings.Contains(string(people), `"agent"`) || strings.Contains(string(people), "next") {
		t.Fatal("list_people", string(people))
	}
	// The agent learns who it is and who is already on the task; it never lists itself.
	if task["you"] != "agent" || len(task["participants"].([]any)) != 0 {
		t.Fatal("viewer or askable participants", task["you"], task["participants"])
	}

	// Ready answers are checked: the recommendation must be one of them.
	if text, isErr := f.tool("ask", map[string]any{"task_id": id, "basis": started["basis"].(string), "question": "CSV 还是 Excel？", "options": []string{"CSV", "Excel"}, "recommended": "PDF"}); !isErr || !strings.Contains(text, "Recommended") {
		t.Fatal("unknown recommendation accepted", text)
	}
	if text, isErr := f.tool("ask", map[string]any{"task_id": id, "basis": started["basis"].(string), "question": "CSV 还是 Excel？", "options": []string{"CSV"}}); !isErr || !strings.Contains(text, "Options") {
		t.Fatal("a single option accepted", text)
	}
	asked := f.ok("ask", map[string]any{"task_id": id, "basis": started["basis"].(string), "question": "CSV 还是 Excel？", "options": []string{" CSV ", "Excel"}, "recommended": "CSV"})
	f.ownerCall("GET", "/tasks/"+id, nil, &w)
	if len(w.Questions) != 1 || w.NextActor != "addressee" {
		t.Fatal("question not waiting on the owner it was asked of", w.NextActor)
	}
	if q := f.ok("read_task", map[string]string{"task_id": id})["open_questions"].([]any)[0].(map[string]any); q["for_you"] != false {
		t.Fatal("a question to the owner is marked for the agent", q)
	} else if opts, _ := json.Marshal(q["options"]); string(opts) != `["CSV","Excel"]` || q["recommended"] != "CSV" {
		t.Fatal("ready answers not read back trimmed", q)
	}
	if w.Questions[0].Recommended != "CSV" || len(w.Questions[0].Options) != 2 {
		t.Fatal("task view misses ready answers", w.Questions[0])
	}
	f.ownerCall("POST", "/tasks/"+id+"/questions/"+w.Questions[0].ID+"/answer", map[string]string{"Body": "用 CSV"}, nil)
	task = f.ok("read_task", map[string]string{"task_id": id})
	timeline, _ := json.Marshal(task["timeline"])
	if !strings.Contains(string(timeline), "用 CSV") || len(task["open_questions"].([]any)) != 0 {
		t.Fatal("answer not visible to agent", string(timeline))
	}

	// The basis returned by ask still carries the execution it was asked from.
	submitted := f.ok("submit_result", map[string]string{"task_id": id, "basis": asked["basis"].(string), "result": "已导出 CSV"})
	if submitted["next_actor"] != "reviewer" {
		t.Fatal("result not waiting on reviewer", submitted)
	}
	task = f.ok("read_task", map[string]string{"task_id": id})
	if task["current_result"].(map[string]any)["text"] != "已导出 CSV" || task["execution"].(map[string]any)["writable"] != true {
		t.Fatal("result", task["current_result"], task["execution"])
	}
}

func TestTransportEdges(t *testing.T) {
	f := setup(t)
	// Notifications are accepted without a body.
	resp := f.post("/mcp", f.agent, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"}, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatal("notification", resp.StatusCode)
	}
	// Unknown methods and batches are JSON-RPC errors; unknown versions get the latest.
	for body, want := range map[string]string{
		`{"jsonrpc":"2.0","id":1,"method":"nope"}`:   "-32601",
		`[{"jsonrpc":"2.0","id":1,"method":"ping"}]`: "-32600",
		`not json`: "-32700",
		`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":"1999-01-01"}}`: `"protocolVersion":"2025-11-25"`,
	} {
		req, _ := http.NewRequest("POST", f.srv.URL+"/v1/mcp", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+f.agent)
		resp, e := http.DefaultClient.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if !strings.Contains(string(raw), want) {
			t.Fatal(body, string(raw))
		}
	}
	// A bad credential is explained inside the tool result.
	f.agent = "bad"
	if text, isErr := f.tool("inbox", nil); !isErr || !strings.Contains(text, "凭证") {
		t.Fatal("bad credential", text)
	}
	// Browsers from another origin are rejected by the shared request envelope.
	req, _ := http.NewRequest("POST", f.srv.URL+"/v1/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("Authorization", "Bearer x")
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatal("foreign origin", resp.StatusCode)
	}
}

// The owner may ask the assigned agent a question; it appears in the agent's
// inbox and the agent answers it through MCP.
func TestAgentAnswersAQuestionAskedOfIt(t *testing.T) {
	f := setup(t)
	var created struct{ Task struct{ ID string } }
	f.ownerCall("POST", "/tasks", map[string]string{"ProjectID": "private", "Title": "t", "Goal": "g", "Criteria": "c"}, &created)
	id := created.Task.ID
	var w snapshot
	f.ownerCall("GET", "/tasks/"+id, nil, &w)
	f.ownerCall("POST", "/tasks/"+id+"/assign", map[string]any{"Subject": "agent"}, nil)
	f.ownerCall("GET", "/tasks/"+id, nil, &w)
	f.ownerCall("POST", "/tasks/"+id+"/questions", map[string]string{"Body": "预计什么时候完成？", "Addressee": "agent"}, nil)

	if text, _ := f.tool("inbox", nil); !strings.Contains(text, "addressee") {
		t.Fatal("agent inbox misses the question", text)
	}
	task := f.ok("read_task", map[string]string{"task_id": id})
	q := task["open_questions"].([]any)[0].(map[string]any)
	if q["asked_of"] != "agent" || q["for_you"] != true || q["id"] == nil {
		t.Fatal("open question", q)
	}
	f.ok("answer_question", map[string]string{"task_id": id, "question_id": q["id"].(string), "text": "今天下班前"})
	task = f.ok("read_task", map[string]string{"task_id": id})
	if len(task["open_questions"].([]any)) != 0 || task["next_actor"] != "assignee" {
		t.Fatal("answer did not close the question", task["open_questions"], task["next_actor"])
	}
}

// An Agent uploads a file, delivers it with a link, and the owner downloads
// the same bytes; the file is visible in read_task and read_file.
func TestAgentDeliversFilesThroughMCP(t *testing.T) {
	f := setup(t)
	f.rpc("initialize", map[string]any{"protocolVersion": "2025-06-18"})
	var created struct{ Task struct{ ID string } }
	f.ownerCall("POST", "/tasks", map[string]string{"ProjectID": "private", "Title": "写报告", "Goal": "报告", "Criteria": "有文件"}, &created)
	id := created.Task.ID
	f.ownerCall("POST", "/tasks/"+id+"/assign", map[string]any{"Subject": "agent"}, nil)
	basis := f.ok("read_task", map[string]string{"task_id": id})["basis"].(string)
	basis = f.ok("start_work", map[string]string{"task_id": id, "basis": basis})["basis"].(string)

	if text, isErr := f.tool("upload_file", map[string]string{"task_id": id, "name": "a.md"}); !isErr {
		t.Fatal("upload without content", text)
	}
	up := f.ok("upload_file", map[string]string{"task_id": id, "name": "report.md", "text": "# 报告\n完成"})
	fileID := up["file_id"].(string)
	bin := f.ok("upload_file", map[string]string{"task_id": id, "name": "x.bin", "content_base64": "AAEC/w=="})
	if text, isErr := f.tool("submit_result", map[string]any{"task_id": id, "basis": basis, "files": []string{"0123456789abcdef0123456789abcdef"}}); !isErr || !strings.Contains(text, "不存在") {
		t.Fatal("unknown file accepted", text)
	}
	submitted := f.ok("submit_result", map[string]any{"task_id": id, "basis": basis, "files": []string{fileID, bin["file_id"].(string)}, "links": []map[string]string{{"url": "https://example.com/doc", "title": "设计文档"}}})
	page := f.ok("read_result", map[string]string{"task_id": id, "result_id": submitted["result_id"].(string)})
	if pf, _ := page["files"].([]any); len(pf) != 2 || pf[0].(map[string]any)["name"] != "report.md" || page["links"] == nil {
		t.Fatal("read_result attachments", page)
	}

	task := f.ok("read_task", map[string]string{"task_id": id})
	result := task["current_result"].(map[string]any)
	files := result["files"].([]any)
	if len(files) != 2 || files[0].(map[string]any)["name"] != "report.md" || result["links"] == nil {
		t.Fatal("result attachments", result)
	}
	read := f.ok("read_file", map[string]string{"task_id": id, "file_id": fileID})
	if read["text"] != "# 报告\n完成" || !strings.HasPrefix(read["media_type"].(string), "text/") {
		t.Fatal("read_file", read)
	}
	if f.ok("read_file", map[string]string{"task_id": id, "file_id": bin["file_id"].(string)})["content_base64"] != "AAEC/w==" {
		t.Fatal("binary read_file")
	}

	req, _ := http.NewRequest("GET", f.srv.URL+"/v1/tasks/"+id+"/files/"+fileID, nil)
	req.Header.Set("Authorization", "Bearer "+f.owner)
	resp, e := http.DefaultClient.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "# 报告\n完成" || !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") || !strings.Contains(resp.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Fatal("download", resp.StatusCode, string(body), resp.Header)
	}
}

// An executing Agent splits its task through MCP: the subtask is created
// under it and the Agent's execution and basis stay usable.
func TestAgentSplitsATaskThroughMCP(t *testing.T) {
	f := setup(t)
	var created struct{ Task struct{ ID string } }
	f.ownerCall("POST", "/tasks", map[string]string{"ProjectID": "private", "Title": "报告", "Goal": "写报告", "Criteria": "完整"}, &created)
	id := created.Task.ID
	if text, isErr := f.tool("create_task", map[string]string{"parent_task_id": id, "title": "资料", "goal": "g"}); !isErr || !strings.Contains(text, "无权") {
		t.Fatal("split before taking part", text)
	}
	f.ownerCall("POST", "/tasks/"+id+"/assign", map[string]any{"Subject": "agent"}, nil)
	basis := f.ok("read_task", map[string]string{"task_id": id})["basis"].(string)
	basis = f.ok("start_work", map[string]string{"task_id": id, "basis": basis})["basis"].(string)
	if text, isErr := f.tool("create_task", map[string]string{"parent_task_id": id, "title": "资料", "goal": "g", "required": "yes"}); !isErr || !strings.Contains(text, "required") {
		t.Fatal("bad required accepted", text)
	}
	out := f.ok("create_task", map[string]any{"parent_task_id": id, "title": "资料", "goal": "收集资料"})
	sub, _ := out["task_id"].(string)
	if sub == "" || !strings.Contains(out["message"].(string), "完成或取消") {
		t.Fatal("create_task", out)
	}
	task := f.ok("read_task", map[string]string{"task_id": id})
	if !strings.Contains(fmt.Sprint(task["subtasks"]), sub) {
		t.Fatal("subtask not listed under the task", task["subtasks"])
	}
	if text, isErr := f.tool("submit_result", map[string]string{"task_id": id, "basis": basis, "result": "太早"}); !isErr || !strings.Contains(text, "read_task") {
		t.Fatal("submitted before the required subtask", text)
	}
	if _, isErr := f.tool("post_message", map[string]string{"task_id": id, "text": "继续写正文"}); isErr {
		t.Fatal("execution fenced by the Agent's own split")
	}
	f.ok("read_task", map[string]string{"task_id": sub})
	if text, isErr := f.tool("create_task", map[string]string{"parent_task_id": id, "title": "x", "goal": "g", "acceptance": "later"}); !isErr || !strings.Contains(text, "acceptance") {
		t.Fatal("bad acceptance accepted", text)
	}
	out = f.ok("create_task", map[string]string{"parent_task_id": id, "title": "自己做", "goal": "g", "criteria": "c", "assignee": "agent"})
	mine, _ := out["task_id"].(string)
	if mine == "" || !strings.Contains(out["message"].(string), "start_work") {
		t.Fatal("self-assigned subtask", out)
	}
	f.ok("start_work", map[string]string{"task_id": mine, "basis": f.ok("read_task", map[string]string{"task_id": mine})["basis"].(string)})
}

// An Agent states a goal by creating a task with the built-in tag.
func TestAgentCreatesGoalThroughMCP(t *testing.T) {
	f := setup(t)
	out := f.ok("create_task", map[string]any{"project_id": "shared", "title": "季度目标", "goal": "达成季度指标", "tags": []string{"目标"}})
	id, _ := out["task_id"].(string)
	if got := fmt.Sprint(f.ok("read_task", map[string]string{"task_id": id})["tags"]); got != "[目标]" {
		t.Fatal("the goal tag was not carried", got)
	}
}

// An Agent reads the tag vocabulary and tags the subtasks it splits by name.
func TestAgentTagsSubtasksThroughMCP(t *testing.T) {
	f := setup(t)
	if text, isErr := f.tool("list_tags", nil); isErr || !strings.Contains(text, "目标") || !strings.Contains(text, "还没有其他标签") {
		t.Fatal("a new space lists the built-in goal tag", text)
	}
	var tag struct{ ID, Name, Description string }
	f.ownerCall("POST", "/tags", map[string]string{"Name": "Security", "Description": "安全风险"}, &tag)
	var old struct {
		ID, Name string
		Version  int64
	}
	f.ownerCall("POST", "/tags", map[string]string{"Name": "旧分类"}, &old)
	f.ownerCall("PATCH", "/tags/"+old.ID, map[string]any{"Name": old.Name, "Archived": true, "ExpectedVersion": old.Version}, nil)
	if text, isErr := f.tool("list_tags", nil); isErr || !strings.Contains(text, "Security") || strings.Contains(text, "旧分类") || strings.Contains(text, "还没有其他标签") {
		t.Fatal("list_tags lists active tags only", text)
	}
	var created struct{ Task struct{ ID string } }
	f.ownerCall("POST", "/tasks", map[string]string{"ProjectID": "private", "Title": "上线", "Goal": "上线新版"}, &created)
	id := created.Task.ID
	f.ownerCall("POST", "/tasks/"+id+"/assign", map[string]any{"Subject": "agent"}, nil)
	f.ok("start_work", map[string]string{"task_id": id, "basis": f.ok("read_task", map[string]string{"task_id": id})["basis"].(string)})
	if text, isErr := f.tool("create_task", map[string]any{"parent_task_id": id, "title": "x", "goal": "g", "tags": "Security"}); !isErr || !strings.Contains(text, "tags") {
		t.Fatal("tags must be an array", text)
	}
	if text, isErr := f.tool("create_task", map[string]any{"parent_task_id": id, "title": "x", "goal": "g", "tags": []string{"nope"}}); !isErr || !strings.Contains(text, "list_tags") {
		t.Fatal("unknown tag name accepted", text)
	}
	if text, isErr := f.tool("create_task", map[string]any{"parent_task_id": id, "title": "x", "goal": "g", "tags": []string{"旧分类"}}); !isErr || !strings.Contains(text, "归档") {
		t.Fatal("archived tag accepted", text)
	}
	out := f.ok("create_task", map[string]any{"parent_task_id": id, "title": "安全评估", "goal": "g", "tags": []string{"security"}})
	sub, _ := out["task_id"].(string)
	read := f.ok("read_task", map[string]string{"task_id": sub})
	if fmt.Sprint(read["tags"]) != "[Security]" {
		t.Fatal("read_task names the subtask's tags", read["tags"])
	}
	if fmt.Sprint(f.ok("read_task", map[string]string{"task_id": id})["tags"]) != "[]" {
		t.Fatal("subtask tags leaked to the parent")
	}
}

// Without parent_task_id, create_task makes a top-level task owned by the
// Agent's owner, which the Agent can then claim.
func TestAgentCreatesTopLevelTaskThroughMCP(t *testing.T) {
	f := setup(t)
	if text, isErr := f.tool("create_task", map[string]any{"project_id": "shared", "title": "x", "goal": "g", "required": true}); !isErr || !strings.Contains(text, "required") {
		t.Fatal("required without a parent accepted", text)
	}
	out := f.ok("create_task", map[string]string{"project_id": "shared", "title": "整理周报", "goal": "汇总本周进展", "assignee": "agent"})
	id, _ := out["task_id"].(string)
	if id == "" || !strings.Contains(out["message"].(string), "已创建任务") {
		t.Fatal("create_task", out)
	}
	task := f.ok("read_task", map[string]string{"task_id": id})
	if task["owner"] != "owner" {
		t.Fatal("top-level task owned by the Agent's owner", task["owner"])
	}
	f.ok("start_work", map[string]string{"task_id": id, "basis": task["basis"].(string)})
}

// A person uses an issued credential exactly as an Agent does; the work still
// belongs to the person, not to the credential.
func TestPersonWorksATaskThroughMCP(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	sec := f.security
	if e := sec.CreateUser(ctx, f.owner, "alice", capsecurity.UserInput{Tenant: "t", Username: "alice", Password: "AlicePassword123!"}); e != nil {
		t.Fatal(e)
	}
	issued, e := sec.Issue(ctx, f.owner, "alice-token", capsecurity.IssueInput{Tenant: "t", Subject: "alice", ExpiresAt: time.Now().Add(time.Hour)})
	if e != nil {
		t.Fatal(e)
	}
	f.agent = issued.Secret
	f.rpc("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test"}})

	var created struct{ Task struct{ ID string } }
	f.ownerCall("POST", "/tasks", map[string]string{"ProjectID": "private", "Title": "整理周报", "Goal": "汇总本周进展", "Criteria": "覆盖全部项目"}, &created)
	id := created.Task.ID
	f.ownerCall("POST", "/tasks/"+id+"/assign", map[string]any{"Subject": "alice"}, nil)

	task := f.ok("read_task", map[string]string{"task_id": id})
	if task["you"] != "alice" || task["execution"].(map[string]any)["writable"] != true {
		t.Fatal("assigned person has no running work", task["you"], task["execution"])
	}
	submitted := f.ok("submit_result", map[string]string{"task_id": id, "basis": task["basis"].(string), "result": "周报已整理"})
	if submitted["next_actor"] != "reviewer" {
		t.Fatal("result not waiting on reviewer", submitted)
	}
}

// A result remains a stable reference and can be consumed without timeline archaeology.
func TestResultReferenceAndPagedRead(t *testing.T) {
	f := setup(t)
	created := f.ok("create_task", map[string]any{"project_id": "shared", "title": "长报告", "goal": "完整审阅", "assignee": "agent", "acceptance": "none"})
	id := created["task_id"].(string)
	task := f.ok("read_task", map[string]string{"task_id": id})
	started := f.ok("start_work", map[string]string{"task_id": id, "basis": task["basis"].(string)})
	body := strings.Repeat("中文😀证据\n", 700)
	submitted := f.ok("submit_result", map[string]string{"task_id": id, "basis": started["basis"].(string), "result": body})
	if submitted["status"] != "completed" {
		t.Fatal("false waiting receipt", submitted)
	}
	resultID, _ := submitted["result_id"].(string)
	if resultID == "" {
		t.Fatal("missing stable result", submitted)
	}
	task = f.ok("read_task", map[string]string{"task_id": id})
	current := task["current_result"].(map[string]any)
	if current["result_id"] != resultID || current["truncated"] != true {
		t.Fatal(current)
	}
	raw, _ := json.Marshal(task)
	if len(raw) > 8192 || strings.Contains(string(raw), body) {
		t.Fatal("overview duplicates long result", len(raw))
	}
	var got strings.Builder
	cursor, pages := "", 0
	for {
		args := map[string]string{"task_id": id, "result_id": resultID, "cursor": cursor}
		if text, _ := f.tool("read_result", args); len(text) > 8192 {
			t.Fatal("result page exceeds tool output view", len(text))
		}
		page := f.ok("read_result", args)
		got.WriteString(page["text"].(string))
		pages++
		cursor, _ = page["next_cursor"].(string)
		if cursor == "" {
			break
		}
	}
	if got.String() != body || pages != 3 {
		t.Fatal("paged body changed", pages)
	}
	var httpPage map[string]any
	f.ownerCall("GET", "/tasks/"+id+"/results/"+resultID, nil, &httpPage)
	if httpPage["result_id"] != resultID || httpPage["text"] == "" {
		t.Fatal(httpPage)
	}
	if text, bad := f.tool("read_result", map[string]string{"task_id": id, "result_id": resultID, "cursor": "-1"}); !bad {
		t.Fatal("invalid cursor accepted", text)
	}
	// A previously readable cursor grants no access after membership revocation.
	if err := f.security.SetMember(context.Background(), f.owner, "revoke-agent", az.Member{Tenant: "t", Subject: "agent", Role: "member", Active: false}); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest("GET", f.srv.URL+"/v1/tasks/"+id+"/results/"+resultID+"?cursor=2000", nil)
	req.Header.Set("Authorization", "Bearer "+f.agent)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatal("stale cursor bypassed revocation", resp.StatusCode)
	}
}

func TestResultHistoryAndReadBoundaries(t *testing.T) {
	f := setup(t)
	created := f.ok("create_task", map[string]any{"project_id": "shared", "title": "验收报告", "goal": "报告", "assignee": "agent", "acceptance": "manual"})
	id := created["task_id"].(string)
	basis := f.ok("read_task", map[string]string{"task_id": id})["basis"].(string)
	basis = f.ok("start_work", map[string]string{"task_id": id, "basis": basis})["basis"].(string)
	first := f.ok("submit_result", map[string]string{"task_id": id, "basis": basis, "result": "第一版"})
	firstRequestID := f.seq
	if first["step"] != "accepting" || !strings.Contains(first["message"].(string), "验收") {
		t.Fatal(first)
	}
	second := f.ok("submit_result", map[string]string{"task_id": id, "basis": first["basis"].(string), "result": "修订版"})
	oldID := first["result_id"].(string)
	replay := f.rpcID(firstRequestID, "tools/call", map[string]any{"name": "submit_result", "arguments": map[string]string{"task_id": id, "basis": basis, "result": "第一版"}})
	var receipt map[string]any
	_ = json.Unmarshal([]byte(replay["content"].([]any)[0].(map[string]any)["text"].(string)), &receipt)
	if receipt["result_id"] != oldID {
		t.Fatal("replay drifted to replacement", receipt)
	}

	if second["result_id"] == oldID {
		t.Fatal("replacement lost history", second)
	}
	if page := f.ok("read_result", map[string]string{"task_id": id, "result_id": oldID}); page["text"] != "第一版" {
		t.Fatal(page)
	}
	asked := f.ok("ask", map[string]string{"task_id": id, "basis": second["basis"].(string), "question": "需要负责人确认范围"})
	blocked := f.ok("submit_result", map[string]string{"task_id": id, "basis": asked["basis"].(string), "result": "待范围确认的最终报告"})
	if blocked["status"] != "active" || blocked["next_actor"] != "addressee" || !strings.Contains(blocked["message"].(string), "待处理") {
		t.Fatal("false review-only receipt", blocked)
	}
	other := f.ok("create_task", map[string]any{"project_id": "shared", "title": "另一任务", "goal": "报告", "assignee": "agent"})["task_id"].(string)
	if text, bad := f.tool("read_result", map[string]string{"task_id": other, "result_id": oldID}); !bad {
		t.Fatal("cross task result", text)
	}
	for _, cursor := range []string{"abc", "99999999999999999999999", "9999"} {
		if text, bad := f.tool("read_result", map[string]string{"task_id": id, "result_id": oldID, "cursor": cursor}); !bad {
			t.Fatal("cursor accepted", cursor, text)
		}
	}
	task := f.ok("read_task", map[string]string{"task_id": id})
	for _, entry := range task["timeline"].([]any) {
		cm := entry.(map[string]any)
		if cm["kind"] != "result" {
			if text, bad := f.tool("read_result", map[string]string{"task_id": id, "result_id": cm["id"].(string)}); !bad {
				t.Fatal("non-result accepted", text)
			}
			break
		}
	}
	if err := f.security.CreateUser(context.Background(), f.owner, "external", capsecurity.UserInput{Tenant: "t", Username: "external", Password: "ExternalUser123!"}); err != nil {
		t.Fatal(err)
	}
	if err := f.security.Create(context.Background(), f.owner, "outsider", identity.Principal{Tenant: "t", ID: "outsider", Kind: "agent", OwnerID: "external"}); err != nil {
		t.Fatal(err)
	}
	issued, err := f.security.Issue(context.Background(), f.owner, "outsider-token", capsecurity.IssueInput{Tenant: "t", Subject: "outsider", ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest("GET", f.srv.URL+"/v1/tasks/"+id+"/results/"+oldID+"?cursor=1", nil)
	req.Header.Set("Authorization", "Bearer "+issued.Secret)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatal("result page bypassed authorization", resp.StatusCode)
	}
}

// Agents see display names in the directory and can search by them; they
// still address people by subject.
func TestListPeopleIncludesName(t *testing.T) {
	f := setup(t)
	if e := f.security.Rename(context.Background(), f.owner, "name-owner", capsecurity.RenameInput{Tenant: "t", Subject: "owner", Name: "张三"}); e != nil {
		t.Fatal(e)
	}
	people, _ := json.Marshal(f.ok("list_people", map[string]string{"query": "张"}))
	if !strings.Contains(string(people), `"subject":"owner"`) || !strings.Contains(string(people), `"name":"张三"`) || strings.Contains(string(people), `"subject":"agent"`) {
		t.Fatal("search by name", string(people))
	}
	people, _ = json.Marshal(f.ok("list_people", map[string]string{"kind": "agent"}))
	if !strings.Contains(string(people), `"name":""`) {
		t.Fatal("unnamed agent", string(people))
	}
}

// find_tasks searches the Agent's readable tasks by title and goal words.
func TestAgentFindsTasksThroughMCP(t *testing.T) {
	f := setup(t)
	if text, isErr := f.tool("find_tasks", map[string]any{}); !isErr || !strings.Contains(text, "query") {
		t.Fatal("missing query", text)
	}
	id := f.ok("create_task", map[string]string{"project_id": "shared", "title": "整理周报", "goal": "汇总本周进展", "assignee": "agent"})["task_id"].(string)
	f.ownerCall("POST", "/tasks", map[string]any{"ProjectID": "private", "Title": "周报 私有", "Goal": "g"}, nil)
	text, isErr := f.tool("find_tasks", map[string]any{"query": "周报 本周"})
	if isErr || !strings.Contains(text, id) || !strings.Contains(text, `"step"`) || strings.Contains(text, "私有") {
		t.Fatal("find", text)
	}
	if text, _ = f.tool("find_tasks", map[string]any{"query": "不存在"}); text != "没有找到标题或期望结果包含这些词的任务。" {
		t.Fatal("miss", text)
	}
}

// The goal is required when a task is created, through HTTP and MCP alike.
func TestCreateRequiresGoal(t *testing.T) {
	f := setup(t)
	for i, goal := range []string{"", "   "} {
		resp := f.post("/tasks", f.owner, map[string]string{"Title": "t", "Goal": goal}, map[string]string{"Idempotency-Key": fmt.Sprint("nogoal-", i)})
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 400 || !strings.Contains(string(b), "Goal") {
			t.Fatalf("HTTP goal %q: %d %s", goal, resp.StatusCode, b)
		}
		if text, isErr := f.tool("create_task", map[string]string{"project_id": "shared", "title": "t", "goal": goal}); !isErr || !strings.Contains(text, "goal") {
			t.Fatalf("MCP goal %q: %s", goal, text)
		}
	}
}

func TestMemberDescriptions(t *testing.T) {
	f := setup(t)
	set := func(key, id, value string, v int64) {
		t.Helper()
		if err := f.security.SetDescription(context.Background(), f.owner, key, id, value, v); err != nil {
			t.Fatal(err)
		}
	}
	set("self-desc", "owner", "方案验收", 0)
	set("bot-desc", "agent", "接口测试", 0)
	set("bot-desc", "agent", "接口测试", 0)
	people, bad := f.tool("list_people", map[string]any{})
	if bad || !strings.Contains(people, "方案验收") || !strings.Contains(people, "接口测试") || strings.Contains(people, "测试与回归") {
		t.Fatal(people)
	}
	if err := f.security.SetDescription(context.Background(), f.agent, "bot-self", "agent", "x", 1); err == nil {
		t.Fatal("agent wrote its description")
	}
	set("clear-desc", "agent", "", 1)
	people, bad = f.tool("list_people", map[string]any{"kind": "agent"})
	if bad || strings.Contains(people, "测试与回归") || strings.Contains(people, "接口测试") || !strings.Contains(people, "agent") {
		t.Fatal(people)
	}
}
