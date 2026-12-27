package sql

import (
	"context"
	"encoding/json"

	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/question"
	"github.com/lengzhao/taskloom/cap/task"
	"gorm.io/gorm"
)

// Keep the original migration models frozen. These are lookup columns,
// never a persisted decision about who can read or act.
type taskRecord struct {
	Key    string `gorm:"primaryKey;size:64;column:row_key"`
	Tenant string `gorm:"size:128;index:idx_task_owner_id,priority:1;index:idx_task_tenant_id,priority:1"`
	Owner  string `gorm:"size:128;index:idx_task_owner_id,priority:2"`
	ID     string `gorm:"size:128;index:idx_task_owner_id,priority:3;index:idx_task_tenant_id,priority:2"`
	Data   []byte
}

func (taskRecord) TableName() string { return "task_rows" }

type questionRecord struct {
	Key       string `gorm:"primaryKey;size:64;column:row_key"`
	Tenant    string `gorm:"size:128;index:idx_inbox_question,priority:1"`
	Addressee string `gorm:"size:128;index:idx_inbox_question,priority:2"`
	Status    string `gorm:"size:16;index:idx_inbox_question,priority:3"`
	TaskID    string `gorm:"size:128"`
	RoundID   string `gorm:"size:64"`
	Seq       int64  `gorm:"autoIncrement:false"`
	Data      []byte
}

func (questionRecord) TableName() string { return "question_rows" }

type assignmentIndex struct {
	Subject string `gorm:"index:idx_inbox_subject,length:128"`
}

func (assignmentIndex) TableName() string { return "assignment_rows" }

func backfillInbox(db *gorm.DB) error {
	// Bound memory and allow interrupted DDL migrations to resume.
	for {
		var rows []taskRow
		if err := db.Where("owner IS NULL").Limit(500).Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			break
		}
		for _, row := range rows {
			var t task.Task
			if err := decodeTask(row.Data, &t); err != nil {
				return err
			}
			if err := db.Model(&taskRecord{}).Where("row_key = ?", row.Key).Update("owner", t.Owner).Error; err != nil {
				return err
			}
		}
	}
	for {
		var rows []questionRow
		if err := db.Where("addressee IS NULL").Limit(500).Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		for _, row := range rows {
			var q question.Question
			if err := json.Unmarshal(row.Data, &q); err != nil {
				return err
			}
			if err := db.Model(&questionRecord{}).Where("row_key = ?", row.Key).Update("addressee", q.Addressee).Error; err != nil {
				return err
			}
		}
	}
}

func (s *Store) InboxCandidates(ctx context.Context, tenant, subject, after string, limit int) ([]task.Task, error) {
	if subject == "" || limit < 0 {
		return nil, fault.ErrInput
	}
	return s.listTasks(ctx, tenant, subject, after, limit)
}

// No source can contribute more than the first limit distinct IDs to a
// page. Keep the subqueries ordered by the same ID as the outer cursor.
// These are only candidates: the caller still checks access and current facts.
func inboxIDs(db *gorm.DB, tenant, subject, after string, limit int) *gorm.DB {
	delegated := db.Model(&currentTask{}).Select("id").Where("tenant = ? AND review_agent = ? AND id > ?", tenant, subject, after)
	owners := db.Model(&taskRecord{}).Select("id").Where("tenant = ? AND owner = ? AND id > ?", tenant, subject, after)
	// SQLite otherwise drives this join from the tenant's ID index to
	// satisfy ORDER BY, probing every task even with no assignments.
	assigned := db.Table("assignment_rows a").Select("t.id AS id").
		Joins("CROSS JOIN task_rows t").
		Where("a.subject = ? AND a.row_key = t.row_key AND t.tenant = ? AND t.id > ?", subject, tenant, after)
	asked := db.Model(&questionRecord{}).Select("DISTINCT task_id AS id").Where("tenant = ? AND addressee = ? AND status = ? AND task_id > ?", tenant, subject, questionOpen, after)
	if limit > 0 {
		delegated = delegated.Order("id ASC").Limit(limit)
		owners = owners.Order("id ASC").Limit(limit)
		assigned = assigned.Order("t.id ASC").Limit(limit)
		asked = asked.Order("id ASC").Limit(limit)
	}
	// Derived tables keep LIMIT inside each branch across SQL dialects.
	return db.Table("(SELECT id FROM (?) o UNION ALL SELECT id FROM (?) a UNION ALL SELECT id FROM (?) q UNION ALL SELECT id FROM (?) d) candidates", owners, assigned, asked, delegated).Select("id")
}
