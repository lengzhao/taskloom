package mcp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/lengzhao/taskloom/cap/identity"
	capsecurity "github.com/lengzhao/taskloom/cap/security"
)

func (f *fixture) colleague(id string) *fixture {
	f.t.Helper()
	ctx := context.Background()
	if err := f.security.Create(ctx, f.owner, "create-"+id, identity.Principal{Tenant: "t", ID: id, Kind: "agent", OwnerID: "owner"}); err != nil {
		f.t.Fatal(err)
	}
	token, err := f.security.Issue(ctx, f.owner, "issue-"+id, capsecurity.IssueInput{Tenant: "t", Subject: id, ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		f.t.Fatal(err)
	}
	return &fixture{t: f.t, srv: f.srv, agent: token.Secret}
}

func (f *fixture) claim(id string) string {
	f.t.Helper()
	v := f.ok("read_task", map[string]string{"task_id": id})
	return f.ok("start_work", map[string]any{"task_id": id, "basis": v["basis"]})["basis"].(string)
}

func TestGoalDelegationThroughFinalAudit(t *testing.T) {
	a := setup(t)
	b := a.colleague("tester")
	var goal struct{ Task struct{ ID string } }
	a.ownerCall("POST", "/tasks", map[string]any{"ProjectID": "private", "Tags": []string{"goal"}, "Title": "性能验证", "Goal": "达到 1000 TPS", "Assignee": "agent", "Acceptance": "manual"}, &goal)
	id := goal.Task.ID
	basis := a.claim(id)
	read := func() map[string]any { return a.ok("read_task", map[string]string{"task_id": id}) }
	for i, evidence := range []string{"800 TPS", "1100 TPS", "1100 TPS，持续一小时"} {
		title := fmt.Sprintf("复测 %d", i)
		req := map[string]any{"name": "create_task", "arguments": map[string]string{"parent_task_id": id, "title": title, "goal": "测量吞吐", "assignee": "tester"}}
		first := a.rpcID(900+i, "tools/call", req)
		replay := a.rpcID(900+i, "tools/call", req)
		if !reflect.DeepEqual(first, replay) {
			t.Fatal("replay changed", replay)
		}
		parent := read()
		if parent["waiting_on_subtasks"] != true || parent["can"].(map[string]any)["submit_result"] != false {
			t.Fatal(parent)
		}
		children := parent["subtasks"].([]any)
		if len(children) != i+1 {
			t.Fatal(children)
		}
		var child string
		for _, raw := range children {
			row := raw.(map[string]any)
			if row["title"] == title {
				child = row["task_id"].(string)
			}
		}
		result := b.ok("submit_result", map[string]string{"task_id": child, "basis": b.claim(child), "result": evidence})
		if result["status"] != "completed" {
			t.Fatal(result)
		}
		proof := a.ok("read_result", map[string]any{"task_id": child, "result_id": result["result_id"]})
		if proof["text"] != evidence || read()["waiting_on_subtasks"] != false {
			t.Fatal(proof)
		}
		if i == 0 {
			continue
		}
		delivery := a.ok("submit_result", map[string]string{"task_id": id, "basis": basis, "result": evidence})
		if delivery["next_actor"] != "reviewer" {
			t.Fatal(delivery)
		}
		verdict := "approved"
		if i == 1 {
			verdict = "rejected"
		}
		a.ownerCall("POST", "/tasks/"+id+"/review", map[string]any{"CommitID": delivery["result_id"], "Outcome": verdict, "Reason": "核对持续时间"}, nil)
		if i == 1 && read()["current_result"].(map[string]any)["review_reason"] != "核对持续时间" {
			t.Fatal(read())
		}
	}
	if read()["status"] != "completed" {
		t.Fatal(read())
	}
}

func TestProjectScopeThroughMCP(t *testing.T) {
	f := setup(t)
	other := f.colleague("outsider")
	var project struct {
		ID      string
		Version int64
	}
	f.ownerCall("POST", "/projects", map[string]any{"Name": "实验", "Members": []string{"agent"}}, &project)
	if project.ID == "" {
		t.Fatal("missing project")
	}
	if s, bad := f.tool("list_projects", nil); bad || !strings.Contains(s, project.ID) {
		t.Fatal(s)
	}
	create := map[string]string{"title": "同名任务", "goal": "实验验证", "project_id": project.ID, "assignee": "agent"}
	if _, bad := other.tool("create_task", create); !bad {
		t.Fatal("outsider filed a task")
	}
	id := f.ok("create_task", create)["task_id"].(string)
	f.claim(id)
	v := f.ok("read_task", map[string]string{"task_id": id})
	if v["project_id"] != project.ID || v["acceptance"] != "none" || v["can"].(map[string]any)["split"] != true {
		t.Fatal(v)
	}
	delete(create, "project_id")
	if _, bad := f.tool("create_task", create); !bad {
		t.Fatal("missing project accepted")
	}
	create["project_id"] = f.ok("create_project", map[string]string{"name": "新项目"})["project_id"].(string)
	outside := f.ok("create_task", create)["task_id"].(string)
	for _, q := range []string{"", "同名"} {
		s, bad := f.tool("find_tasks", map[string]string{"project_id": project.ID, "query": q})
		if bad || !strings.Contains(s, id) || strings.Contains(s, outside) {
			t.Fatal(s)
		}
	}
	if s, bad := other.tool("find_tasks", map[string]string{"project_id": project.ID}); bad || !strings.Contains(s, id) {
		t.Fatal(s)
	}
	var second struct{ Task struct{ ID string } }
	f.ownerCall("POST", "/tasks", map[string]string{"Title": "只通过项目可见", "Goal": "复核", "ProjectID": project.ID}, &second)
	seen := map[string]bool{}
	cursor := ""
	for page := 0; ; page++ {
		if page > 2 {
			t.Fatal("paging did not terminate")
		}
		req, err := http.NewRequest("GET", f.srv.URL+"/v1/tasks?project_id="+project.ID+"&limit=1&cursor="+cursor, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+f.agent)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var rows []struct{ Task struct{ ID string } }
		err = json.NewDecoder(res.Body).Decode(&rows)
		res.Body.Close()
		if res.StatusCode != 200 || err != nil || len(rows) > 1 {
			t.Fatal(res.StatusCode, err, rows)
		}
		for _, r := range rows {
			if seen[r.Task.ID] {
				t.Fatal("duplicate row", r)
			}
			seen[r.Task.ID] = true
		}
		cursor = res.Header.Get("X-Next-Cursor")
		if cursor == "" {
			break
		}
	}
	if len(seen) != 2 || !seen[second.Task.ID] || !seen[id] {
		t.Fatal(seen)
	}
	f.ownerCall("PATCH", "/projects/"+project.ID, map[string]any{"Name": "实验", "Archived": true, "Members": []string{"agent"}, "ExpectedVersion": project.Version}, &project)
	create["project_id"] = project.ID
	if _, bad := f.tool("create_task", create); !bad {
		t.Fatal("archived project accepted new top-level task")
	}
	f.ownerCall("PATCH", "/projects/"+project.ID, map[string]any{"Name": "实验", "Archived": true, "Members": []string{}, "ExpectedVersion": project.Version}, nil)
	s, bad := f.tool("find_tasks", map[string]string{"project_id": project.ID})
	if bad || !strings.Contains(s, second.Task.ID) || !strings.Contains(s, id) {
		t.Fatal("owner and active assignment still allow project reads", s)
	}
}

func TestWaitThroughMCP(t *testing.T) {
	f := setup(t)
	id := f.ok("create_task", map[string]string{"project_id": "shared", "title": "wait", "goal": "check", "assignee": "agent"})["task_id"].(string)
	f.claim(id)
	read := func() map[string]any { return f.ok("read_task", map[string]string{"task_id": id}) }
	v := read()
	args := map[string]any{"task_id": id, "wait_version": v["wait_version"]}
	if _, bad := f.tool("wait", args); !bad {
		t.Fatal("missing dependency accepted")
	}
	dep := f.ok("create_task", map[string]string{"project_id": "shared", "title": "dependency", "goal": "work", "assignee": "agent"})["task_id"].(string)
	args["tasks"] = []string{dep}
	if s, bad := f.tool("wait", args); bad {
		t.Fatal(s)
	}
	v = read()
	if v["wait"] == nil {
		t.Fatal("missing wait")
	}
	if _, bad := f.tool("wait", args); !bad {
		t.Fatal("stale edit")
	}
	if s, bad := f.tool("wait", map[string]any{"task_id": id, "wait_version": v["wait_version"], "clear": true}); bad {
		t.Fatal(s)
	}
	if read()["wait"] != nil {
		t.Fatal("not cleared")
	}
}
