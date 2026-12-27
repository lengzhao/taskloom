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

func TestReviewerWaitAndCancellation(t *testing.T) {
	worker := setup(t)
	reviewer := worker.colleague("auditor")
	human := &fixture{t: t, srv: worker.srv, agent: worker.owner}
	create := func(title string) string {
		id := human.ok("create_task", map[string]any{"project_id": "private", "title": title, "goal": "g", "owner": "auditor", "acceptance": "manual"})["task_id"].(string)
		reviewer.ok("assign_task", map[string]string{"task_id": id, "to": "agent"})
		return id
	}
	id, dep := create("implementation"), create("review")
	read := func(id string) map[string]any { return reviewer.ok("read_task", map[string]string{"task_id": id}) }
	result := worker.ok("submit_result", map[string]any{"task_id": id, "basis": worker.claim(id), "result": "v1"})["result_id"]
	v := read(id)
	if v["can_wait"] != true || v["next_actor"] != "reviewer" {
		t.Fatal(v)
	}
	wait := map[string]any{"task_id": id, "tasks": []string{dep}, "wait_version": v["wait_version"]}
	if _, bad := reviewer.tool("wait", wait); !bad {
		t.Fatal("missing result")
	}
	wait["result_id"] = "old"
	if _, bad := reviewer.tool("wait", wait); !bad {
		t.Fatal("stale result")
	}
	wait["result_id"] = result
	if _, bad := worker.tool("wait", wait); !bad {
		t.Fatal("assignee paused review")
	}
	if msg, bad := reviewer.tool("wait", wait); bad {
		t.Fatal(msg)
	}
	if _, bad := reviewer.tool("wait", wait); !bad {
		t.Fatal("stale version")
	}
	v = read(id)
	if v["can_clear_wait"] != true || v["wait"] == nil || v["next_actor"] != "" {
		t.Fatal(v)
	}
	if msg, bad := reviewer.tool("inbox", nil); bad || strings.Contains(msg, id) {
		t.Fatal(msg)
	}
	basis := worker.claim(dep)
	if _, bad := worker.tool("cancel_task", map[string]any{"task_id": dep, "basis": basis, "reason": "unauthorized"}); !bad {
		t.Fatal("assignee cancelled")
	}
	if _, bad := reviewer.tool("cancel_task", map[string]any{"task_id": dep, "basis": v["basis"], "reason": "wrong task"}); !bad {
		t.Fatal("wrong basis")
	}
	target := read(dep)
	if target["can"].(map[string]any)["cancel_task"] != true {
		t.Fatal(target)
	}
	args := map[string]any{"task_id": dep, "basis": target["basis"]}
	if _, bad := reviewer.tool("cancel_task", args); !bad {
		t.Fatal("missing reason")
	}
	args["reason"] = "已由新版复测替代"
	if r := reviewer.ok("cancel_task", args); r["status"] != "cancelled" {
		t.Fatal(r)
	}
	if r := reviewer.rpcID(reviewer.seq, "tools/call", map[string]any{"name": "cancel_task", "arguments": args}); r["isError"] == true {
		t.Fatal(r)
	}
	if _, bad := worker.tool("submit_result", map[string]any{"task_id": dep, "basis": basis, "result": "late"}); !bad {
		t.Fatal("late result")
	}
	var cancellations int
	for _, entry := range read(dep)["timeline"].([]any) {
		row := entry.(map[string]any)
		if row["kind"] == "task.cancelled" {
			cancellations++
			if row["text"] != args["reason"] || row["author"] != "auditor" {
				t.Fatal(row)
			}
		}
	}
	if cancellations != 1 {
		t.Fatalf("cancellations=%d", cancellations)
	}
	if read(dep)["can"].(map[string]any)["cancel_task"] != false {
		t.Fatal("terminal cancel advertised")
	}
	if v = read(id); v["next_actor"] != "reviewer" || v["wait"] != nil || v["status"] != "active" {
		t.Fatal(v)
	}
	dep = create("second review")
	wait["tasks"] = []string{dep}
	wait["wait_version"] = v["wait_version"]
	if msg, bad := reviewer.tool("wait", wait); bad {
		t.Fatal(msg)
	}
	reviewer.ok("review_result", map[string]any{"task_id": id, "result_id": result, "outcome": "rejected", "reason": "fix"})
	if v = read(id); v["wait"] != nil || v["next_actor"] != "assignee" {
		t.Fatal(v)
	}
}

func TestDelegateOneReview(t *testing.T) {
	f := setup(t)
	agent := f.colleague("auditor")
	owner := &fixture{t: t, srv: f.srv, agent: f.owner}
	var created struct{ Task struct{ ID string } }
	f.ownerCall("POST", "/tasks", map[string]string{"ProjectID": "private", "Title": "转交验收", "Goal": "g", "Assignee": "agent", "Acceptance": "manual"}, &created)
	id := created.Task.ID
	basis := f.claim(id)
	for i, body := range []string{"v1", "v2"} {
		result := f.ok("submit_result", map[string]any{"task_id": id, "basis": basis, "result": body})["result_id"]
		read := func(client *fixture) bool {
			return client.ok("read_task", map[string]string{"task_id": id})["can"].(map[string]any)["review_result"].(bool)
		}
		if !read(owner) || read(agent) {
			t.Fatal("new result should return to owner")
		}
		var v struct {
			Task     struct{ Owner string }
			Assignee string
			Review   struct{ Reviewer string }
		}
		f.ownerCall("POST", "/tasks/"+id+"/review/delegate", map[string]any{"CommitID": result, "Agent": "auditor"}, &v)
		if v.Task.Owner != "owner" || v.Assignee != "agent" || v.Review.Reviewer != "auditor" || read(owner) || !read(agent) {
			t.Fatalf("wrong roles %+v", v)
		}
		if msg, bad := agent.tool("inbox", nil); bad || !strings.Contains(msg, id) {
			t.Fatal(msg)
		}
		args := map[string]any{"task_id": id, "result_id": result, "outcome": "approved"}
		if _, bad := owner.tool("review_result", args); !bad {
			t.Fatal("owner retained delegated right")
		}
		if i == 0 {
			args["outcome"] = "rejected"
			args["reason"] = "补测试"
			if r := agent.ok("review_result", args); r["next_actor"] != "assignee" {
				t.Fatal(r)
			}
		} else if r := agent.ok("review_result", args); r["status"] != "completed" {
			t.Fatal(r)
		}
	}
}
