package sql

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/lengzhao/taskloom/cap/question"
	"github.com/lengzhao/taskloom/cap/task"
)

func TestInboxBackfillAndCursor(t *testing.T) {
	ctx := t.Context()
	c := Config{DSN: filepath.Join(t.TempDir(), "db")}
	s, _ := New(c)
	if err := s.Open(ctx); err != nil {
		t.Fatal(err)
	}
	defer s.Close(ctx)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	// Simulate the pre-index schema, including overlapping roles and
	// multiple unanswered questions addressed to the same person.
	for _, ddl := range []string{"DROP INDEX idx_task_owner_id", "DROP INDEX idx_task_tenant_id", "DROP INDEX idx_inbox_question", "DROP INDEX idx_inbox_subject", "ALTER TABLE task_rows DROP COLUMN owner", "ALTER TABLE question_rows DROP COLUMN addressee"} {
		must(s.db.Exec(ddl).Error)
	}
	must(s.db.Delete(&migrationRecord{}, "id = ?", "task/002").Error)
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		owner := "other"
		if id == "a" || id == "d" {
			owner = "me"
		}
		data, err := encodeTask(task.Task{Tenant: "t", ID: id, Owner: owner})
		must(err)
		must(s.db.Create(&taskRow{Key: key("t", id), Tenant: "t", ID: id, Data: data}).Error)
	}
	for _, id := range []string{"a", "b"} {
		must(s.db.Create(&assignmentRow{Key: key("t", id), Subject: "me"}).Error)
	}
	for _, id := range []string{"q1", "q2", "q3"} {
		taskID := "c"
		if id == "q3" {
			taskID = "e"
		}
		data, err := json.Marshal(question.Question{Tenant: "t", TaskID: taskID, ID: id, Addressee: "me"})
		must(err)
		must(s.db.Create(&questionRow{Key: id, Tenant: "t", TaskID: taskID, Status: questionOpen, Data: data}).Error)
	}
	must(s.Close(ctx))
	upgraded, _ := New(c)
	must(upgraded.Open(ctx))
	defer upgraded.Close(ctx)
	check := func(tenant, subject string, limit int, want string) {
		t.Helper()
		got, after := "", ""
		for {
			rows, err := upgraded.InboxCandidates(ctx, tenant, subject, after, limit)
			must(err)
			for _, r := range rows {
				if r.ID <= after {
					t.Fatal("cursor stalled", r)
				}
				got += r.ID
				after = r.ID
			}
			if limit == 0 || len(rows) < limit {
				break
			}
		}
		if got != want {
			t.Fatalf("got %s want %s", got, want)
		}
	}
	check("t", "me", 0, "abcde")
	check("t", "me", 2, "abcde")
	check("other", "me", 1, "")
	must(upgraded.Do(ctx, func(tx context.Context) error { _, err := upgraded.SetOwner(tx, "t", "d", "other"); return err }))
	check("t", "me", 1, "abce")
}
