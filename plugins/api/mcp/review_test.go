package mcp_test

import (
	"strings"
	"testing"
)

func TestReviewResult(t *testing.T) {
	f := setup(t)
	owner := &fixture{t: t, srv: f.srv, agent: f.owner}
	var created struct{ Task struct{ ID string } }
	f.ownerCall("POST", "/tasks", map[string]string{"ProjectID": "private", "Title": "验收", "Goal": "g", "Criteria": "c", "Assignee": "agent", "Acceptance": "manual"}, &created)
	id := created.Task.ID
	basis := f.claim(id)
	submit := func(body string) any {
		return f.ok("submit_result", map[string]any{"task_id": id, "basis": basis, "result": body})["result_id"]
	}
	canReview := func(client *fixture) bool {
		return client.ok("read_task", map[string]string{"task_id": id})["can"].(map[string]any)["review_result"].(bool)
	}
	args := map[string]any{"task_id": id, "result_id": submit("v1"), "outcome": "approved"}
	if canReview(f) || !canReview(owner) {
		t.Fatal("wrong review permissions")
	}
	if _, bad := f.tool("review_result", args); !bad {
		t.Fatal("non-owner agent approved")
	}
	args["outcome"] = "rejected"
	if _, bad := owner.tool("review_result", args); !bad {
		t.Fatal("missing reason accepted")
	}
	args["reason"] = "缺测试"
	if r := owner.ok("review_result", args); r["next_actor"] != "assignee" || canReview(owner) {
		t.Fatal(r)
	}
	if r := f.ok("read_task", map[string]string{"task_id": id})["current_result"].(map[string]any); r["review_reason"] != "缺测试" {
		t.Fatal(r)
	}
	latest := submit("v2")
	args["outcome"] = "approved"
	delete(args, "reason")
	if msg, bad := owner.tool("review_result", args); !bad || !strings.Contains(msg, "result_changed") {
		t.Fatal(msg)
	}
	args["result_id"] = latest
	if r := owner.ok("review_result", args); r["status"] != "completed" || r["result_id"] != latest {
		t.Fatal(r)
	}
	if r := owner.rpcID(owner.seq, "tools/call", map[string]any{"name": "review_result", "arguments": args}); r["isError"] == true {
		t.Fatal(r)
	}
	if canReview(owner) {
		t.Fatal("completed task is reviewable")
	}
}

func TestAgentOwnerReview(t *testing.T) {
	worker := setup(t)
	reviewer := worker.colleague("auditor")
	human := &fixture{t: t, srv: worker.srv, agent: worker.owner}
	created := human.ok("create_task", map[string]any{"project_id": "private", "title": "验收", "goal": "g", "owner": "auditor", "acceptance": "manual"})
	id := created["task_id"].(string)
	reviewer.ok("assign_task", map[string]string{"task_id": id, "to": "agent"})
	submitted := worker.ok("submit_result", map[string]any{"task_id": id, "basis": worker.claim(id), "result": "v1"})
	args := map[string]any{"task_id": id, "result_id": submitted["result_id"], "outcome": "approved"}
	if _, bad := human.tool("review_result", args); !bad {
		t.Fatal("agent's human owner reviewed on its behalf")
	}
	if msg, bad := reviewer.tool("inbox", nil); bad || !strings.Contains(msg, id) {
		t.Fatal(msg)
	}
	if r := reviewer.ok("read_task", map[string]string{"task_id": id}); r["can"].(map[string]any)["review_result"] != true {
		t.Fatal(r["can"])
	}
	if r := reviewer.ok("review_result", args); r["status"] != "completed" {
		t.Fatal(r)
	}
}

func TestHandoverPendingReviewToAgent(t *testing.T) {
	f := setup(t)
	reviewer := f.colleague("auditor")
	var created struct{ Task struct{ ID string } }
	f.ownerCall("POST", "/tasks", map[string]string{"ProjectID": "private", "Title": "移交", "Goal": "g", "Assignee": "agent", "Acceptance": "manual"}, &created)
	id := created.Task.ID
	result := f.ok("submit_result", map[string]any{"task_id": id, "basis": f.claim(id), "result": "v1"})
	f.ownerCall("POST", "/tasks/"+id+"/owner", map[string]string{"Owner": "auditor", "SeenOwner": "owner"}, nil)
	args := map[string]any{"task_id": id, "result_id": result["result_id"], "outcome": "rejected", "reason": "请补测试"}
	previous := &fixture{t: t, srv: f.srv, agent: f.owner}
	if _, bad := previous.tool("review_result", args); !bad {
		t.Fatal("previous owner retained approval rights")
	}
	if r := reviewer.ok("review_result", args); r["next_actor"] != "assignee" {
		t.Fatal(r)
	}
}
