package mcp_test

import (
	"fmt"
	"net/http"
	"strconv"
	"testing"

	"github.com/lengzhao/taskloom/cap/taskview"
)

func TestIncrementalTimeline(t *testing.T) {
	f := setup(t)
	var created taskview.View
	f.ownerCall("POST", "/tasks", map[string]string{"ProjectID": "private", "Title": "incremental", "Goal": "g"}, &created)
	id := created.Task.ID
	f.ownerCall("POST", "/tasks/"+id+"/assign", map[string]string{"Subject": "agent"}, nil)
	initial := f.ok("read_task", map[string]string{"task_id": id})
	rows := initial["timeline"].([]any)
	cursor, ok := rows[len(rows)-1].(map[string]any)["sequence"].(string)
	if !ok {
		t.Fatal("timeline needs sequence for incremental reads", rows)
	}
	var other taskview.View
	f.ownerCall("POST", "/tasks", map[string]string{"ProjectID": "private", "Title": "other", "Goal": "g"}, &other)
	for i := 0; i < 125; i++ {
		if i == 7 {
			f.ownerCall("POST", "/tasks/"+other.Task.ID+"/commits", map[string]string{"Body": "unrelated"}, nil)
		}
		f.ownerCall("POST", "/tasks/"+id+"/commits", map[string]string{"Body": fmt.Sprintf("new-%03d", i)}, nil)
	}
	local := strconv.Itoa(len(rows))
	delta := f.ok("read_task", map[string]string{"task_id": id, "after_task": local})
	if delta["next_after_task"] != strconv.Itoa(len(rows)+20) || delta["timeline"].([]any)[0].(map[string]any)["text"] != "new-000" {
		t.Fatal(delta)
	}
	var localPage taskview.View
	f.ownerCall("GET", "/tasks/"+id+"?after_task="+local, nil, &localPage)
	if len(localPage.Commits) != 100 || !localPage.More {
		t.Fatal("local page")
	}
	for i, c := range localPage.Commits {
		if c.TaskSequence != int64(len(rows)+i+1) {
			t.Fatal(c)
		}
	}
	// HTTP must return the first unseen page, not just the newest page.
	var page taskview.View
	f.ownerCall("GET", "/tasks/"+id+"?after="+cursor, nil, &page)
	if len(page.Commits) != 100 || page.Commits[0].Body != "new-000" || page.Commits[99].Body != "new-099" {
		t.Fatal("HTTP incremental page", len(page.Commits))
	}
	if !page.More {
		t.Fatal("missing HTTP continuation")
	}
	cursorHTTP := strconv.FormatInt(page.Commits[99].Sequence, 10)
	page = taskview.View{}
	f.ownerCall("GET", "/tasks/"+id+"?after="+cursorHTTP, nil, &page)
	if len(page.Commits) != 25 || page.Commits[0].Body != "new-100" || page.More {
		t.Fatal("HTTP continuation", page.Commits)
	}
	// Default and backward pages retain latest-first selection, oldest-first presentation.
	latest := f.ok("read_task", map[string]string{"task_id": id})
	recent := latest["timeline"].([]any)
	if len(recent) != 20 || recent[0].(map[string]any)["task_sequence"] != strconv.Itoa(len(rows)+106) || recent[0].(map[string]any)["text"] != "new-105" {
		t.Fatal("default page", latest)
	}
	older := f.ok("read_task", map[string]string{"task_id": id, "before": latest["earlier_before"].(string)})
	if older["timeline"].([]any)[19].(map[string]any)["text"] != "new-104" {
		t.Fatal("backward page", older)
	}
	count := 0
	for {
		out := f.ok("read_task", map[string]string{"task_id": id, "after": cursor})
		for _, row := range out["timeline"].([]any) {
			entry := row.(map[string]any)
			if entry["task_sequence"] != strconv.Itoa(len(rows)+count+1) || entry["text"] != fmt.Sprintf("new-%03d", count) {
				t.Fatal("gap or duplicate", count, entry)
			}
			cursor = entry["sequence"].(string)
			count++
		}
		if out["next_after"] == nil {
			break
		}
		if out["next_after"] != cursor {
			t.Fatal("wrong continuation", out)
		}
	}
	if count != 125 {
		t.Fatal("missing records", count)
	}
	empty := f.ok("read_task", map[string]string{"task_id": id, "after": cursor})
	if len(empty["timeline"].([]any)) != 0 || empty["basis"] == nil {
		t.Fatal("empty delta must retain snapshot", empty)
	}
	for _, args := range []map[string]string{
		{"after_task": "-1"}, {"after_task": "0", "after": "0"}, {"after": "-1"}, {"after": "bad"}, {"after": "1", "before": "1"}, {"after": "9223372036854775808"},
	} {
		args["task_id"] = id
		if text, bad := f.tool("read_task", args); !bad {
			t.Fatal("accepted invalid cursor", args, text)
		}
	}
	for _, query := range []string{"after_task=-1", "after_task=0&before=1", "after=-1", "after=bad", "after=0&before=1", "after=9223372036854775808"} {
		req, _ := http.NewRequest("GET", f.srv.URL+"/v1/tasks/"+id+"?"+query, nil)
		req.Header.Set("Authorization", "Bearer "+f.owner)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 400 {
			t.Fatal(query, resp.StatusCode)
		}
	}
	// after=0 is explicitly incremental, and does not mean newest.
	first := f.ok("read_task", map[string]string{"task_id": id, "after": "0"})
	if first["timeline"].([]any)[0].(map[string]any)["id"] != rows[0].(map[string]any)["id"] {
		t.Fatal("after=0 skipped history", first)
	}
	// An unassigned Agent may read its owner’s timeline across projects.
	var private taskview.View
	f.ownerCall("POST", "/tasks", map[string]string{"ProjectID": "private", "Title": "private", "Goal": "g"}, &private)
	if text, bad := f.tool("read_task", map[string]string{"task_id": private.Task.ID, "after": cursor}); bad {
		t.Fatal("owner read denied", text)
	}
	// A previously valid cursor cannot bypass immediate membership revocation.
	f.ownerCall("POST", "/admin/members", map[string]any{"Subject": "agent", "Role": "member", "Active": false}, nil)
	if text, bad := f.tool("read_task", map[string]string{"task_id": id, "after": cursor}); !bad {
		t.Fatal("revoked Agent reads delta", text)
	}

}
