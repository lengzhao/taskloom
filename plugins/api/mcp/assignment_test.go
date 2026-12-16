package mcp_test

import (
	"strings"
	"testing"
)

func TestInitialAssignmentAndDiscovery(t *testing.T) {
	f := setup(t)
	other := f.colleague("tester")
	people, bad := f.tool("list_people", map[string]string{})
	if bad || !strings.Contains(people, "测试与回归") || strings.Contains(people, "跨租户") || strings.Contains(people, "不能用于人") {
		t.Fatal(people)
	}
	parent := f.ok("create_task", map[string]string{"project_id": "shared", "title": "主任务", "goal": "集成", "assignee": "agent"})["task_id"].(string)
	f.claim(parent)
	id := f.ok("create_task", map[string]string{"title": "子任务", "goal": "回归", "parent_task_id": parent})["task_id"].(string)
	read := func(actor *fixture) map[string]any {
		return actor.ok("read_task", map[string]string{"task_id": id})["can"].(map[string]any)
	}
	if c := read(f); c["assign_task"] != true || c["reassign"] != false || c["post_message"] != true || c["start_work"] != false {
		t.Fatal(c)
	}
	filters := map[string]any{"unassigned": true, "owner": "owner", "status": "active", "parent_task_id": parent}
	if s, bad := f.tool("find_tasks", filters); bad || !strings.Contains(s, id) || strings.Contains(s, "主任务") {
		t.Fatal(s)
	}
	f.ownerCall("POST", "/tasks/"+id+"/participants", map[string]any{"Subject": "tester", "Present": true}, nil)
	args := map[string]string{"task_id": id, "to": "tester"}
	if read(other)["assign_task"] != false {
		t.Fatal("participant can assign")
	}
	if s, bad := other.tool("assign_task", args); !bad {
		t.Fatal(s)
	}
	req := map[string]any{"name": "assign_task", "arguments": args}
	for range 2 {
		if r := f.rpcID(800, "tools/call", req); r["isError"] == true {
			t.Fatal(r)
		}
	}
	if c := read(other); c["assign_task"] != false || c["reassign"] != true || c["start_work"] != true {
		t.Fatal(c)
	}
	if s, bad := f.tool("assign_task", map[string]string{"task_id": id, "to": "agent"}); !bad {
		t.Fatal(s)
	}
	if s, bad := f.tool("find_tasks", filters); bad || strings.Contains(s, id) {
		t.Fatal(s)
	}
	filters["assignee"] = "tester"
	if s, bad := f.tool("find_tasks", filters); !bad {
		t.Fatal(s)
	}
	filters["unassigned"] = false
	if s, bad := f.tool("find_tasks", filters); bad || !strings.Contains(s, id) {
		t.Fatal(s)
	}
	basis := other.claim(id)
	other.ok("ask", map[string]string{"task_id": id, "basis": basis, "to": "agent", "question": "需要哪些证据？"})
	if read(other)["close_question"] != true || read(other)["answer_question"] != false || read(f)["answer_question"] != true || read(f)["close_question"] != false {
		t.Fatal("question actions must follow asker and addressee")
	}
	f.ok("reassign", map[string]string{"task_id": id, "to": "agent"})
	if c := read(other); c["post_message"] != false || c["ask"] != false || c["submit_result"] != false || c["reassign"] != false {
		t.Fatal("fenced handler", c)
	}
	for _, args := range []map[string]any{{"status": "invalid"}, {"unassigned": "false"}} {
		if s, bad := f.tool("find_tasks", args); !bad {
			t.Fatal(s)
		}
	}
}

func TestDeferredAssignmentPolicy(t *testing.T) {
	for _, policy := range []string{"self", "none"} {
		t.Run(policy, func(t *testing.T) {
			f := setupPolicy(t, policy)
			id := f.ok("create_task", map[string]string{"project_id": "shared", "title": "计划", "goal": "安排"})["task_id"].(string)
			view := f.ok("read_task", map[string]string{"task_id": id})
			if (view["assignment_scope"] == "self") != (policy == "self") || view["can"].(map[string]any)["assign_task"] != (policy == "self") {
				t.Fatal(view)
			}
			if s, bad := f.tool("assign_task", map[string]string{"task_id": id, "to": "owner"}); !bad {
				t.Fatal(s)
			}
			if s, bad := f.tool("assign_task", map[string]string{"task_id": id, "to": "agent"}); bad != (policy == "none") {
				t.Fatal(s)
			}
		})
	}
}

func TestInitialAssignmentRaceAndRevocation(t *testing.T) {
	f := setup(t)
	id := f.ok("create_task", map[string]string{"project_id": "shared", "title": "分工", "goal": "单次分配"})["task_id"].(string)
	endpoint := "/tasks/" + id + "/assign-initial"
	codes := make(chan int, 2)
	for _, subject := range []string{"owner", "agent"} {
		go func() {
			code := 0
			defer func() { codes <- code }()
			resp := f.post(endpoint, f.owner, map[string]string{"Subject": subject}, map[string]string{"Idempotency-Key": "first-" + subject})
			resp.Body.Close()
			code = resp.StatusCode
		}()
	}
	a, b := <-codes, <-codes
	if !(a == 200 && b == 409 || a == 409 && b == 200) {
		t.Fatal(a, b)
	}
	var v struct{ Assignee string }
	f.ownerCall("GET", "/tasks/"+id, nil, &v)
	if v.Assignee != "owner" && v.Assignee != "agent" {
		t.Fatal(v)
	}
	id = f.ok("create_task", map[string]string{"project_id": "shared", "title": "权限", "goal": "撤销"})["task_id"].(string)
	req := map[string]any{"name": "assign_task", "arguments": map[string]string{"task_id": id, "to": "owner"}}
	if r := f.rpcID(801, "tools/call", req); r["isError"] == true {
		t.Fatal(r)
	}
	f.ownerCall("POST", "/tasks/"+id+"/participants", map[string]any{"Subject": "agent", "Present": false}, nil)
	if r := f.rpcID(801, "tools/call", req); r["isError"] != true {
		t.Fatal("replay after revocation", r)
	}
}
