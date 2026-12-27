package sql

import (
	"context"
	"encoding/json"

	"github.com/lengzhao/taskloom/cap/fault"

	"github.com/lengzhao/taskloom/cap/task"
	"gorm.io/gorm"
)

type taskRow struct {
	Key    string `gorm:"primaryKey;size:64;column:row_key"`
	Tenant string `gorm:"size:128;index"`
	ID     string `gorm:"size:128"`
	Data   []byte
}

func (s *Store) CreateTask(ctx context.Context, t task.Task) error {
	return s.use(ctx, true, func(db *gorm.DB) error {
		seq, err := nextSequence(db)
		if err != nil {
			return err
		}
		t.Sequence = seq
		b, err := encodeTask(t)
		if err != nil {
			return err
		}
		return db.Create(&treeTask{ParentID: t.ParentID, Owner: t.Owner, Key: key(t.Tenant, t.ID), Tenant: t.Tenant, ID: t.ID, Data: b}).Error
	})
}
func (s *Store) GetTask(ctx context.Context, tenant, id string) (task.Task, error) {
	var r currentTask
	var t task.Task
	err := s.use(ctx, false, func(db *gorm.DB) error {
		if err := db.First(&r, "row_key = ?", key(tenant, id)).Error; err != nil {
			return err
		}
		err := decodeTask(r.Tree.Data, &t)
		t.ParentID, t.ReviewAgent = r.Tree.ParentID, r.ReviewAgent
		return err
	})
	return t, err
}
func (s *Store) ListTasks(ctx context.Context, tenant string) ([]task.Task, error) {
	return s.listTasks(ctx, tenant, "", "", 0)
}
func (s *Store) ListTasksAfter(ctx context.Context, tenant, after string, limit int) ([]task.Task, error) {
	if limit < 1 {
		return nil, fault.ErrInput
	}
	return s.listTasks(ctx, tenant, "", after, limit)
}
func (s *Store) listTasks(ctx context.Context, tenant, subject, after string, limit int) ([]task.Task, error) {
	var rows []currentTask
	out := []task.Task{}
	err := s.use(ctx, false, func(db *gorm.DB) error {
		q := db.Where("tenant = ?", tenant).Order("id ASC")
		if subject != "" {
			q = q.Where("id IN (?)", inboxIDs(db, tenant, subject, after, limit))
		} else {
			q = q.Where("id > ?", after)
		}
		if limit > 0 {
			q = q.Limit(limit)
		}
		if err := q.Find(&rows).Error; err != nil {
			return err
		}
		for _, r := range rows {
			var t task.Task
			if err := decodeTask(r.Tree.Data, &t); err != nil {
				return err
			}
			t.ParentID, t.ReviewAgent = r.Tree.ParentID, r.ReviewAgent
			out = append(out, t)
		}
		return nil
	})
	return out, err
}

func (s *Store) SetTags(ctx context.Context, tenant, taskID string, tags []string) (task.Task, error) {
	return s.updateTask(ctx, tenant, taskID, func(t *task.Task) { t.Tags = tags })
}

func (s *Store) updateTask(ctx context.Context, tenant, taskID string, change func(*task.Task)) (task.Task, error) {
	var out task.Task
	e := s.use(ctx, true, func(db *gorm.DB) error {
		var row currentTask
		if e := db.First(&row, "row_key = ?", key(tenant, taskID)).Error; e != nil {
			return e
		}
		if e := decodeTask(row.Tree.Data, &out); e != nil {
			return e
		}
		out.ParentID, out.ReviewAgent = row.Tree.ParentID, row.ReviewAgent
		change(&out)
		b, e := encodeTask(out)
		if e != nil {
			return e
		}
		return db.Model(&taskRecord{}).Where("row_key = ?", row.Tree.Key).Updates(map[string]any{"data": b, "owner": out.Owner, "review_agent": out.ReviewAgent}).Error
	})
	return out, e
}

func (s *Store) SetOwner(ctx context.Context, tenant, taskID, owner string) (task.Task, error) {
	return s.updateTask(ctx, tenant, taskID, func(t *task.Task) { t.Owner, t.ReviewAgent = owner, "" })
}

// storedTask keeps the fields a caller never reads, the tenant and the
// creation sequence, in the stored JSON; task.Task leaves them out of its own.
type storedTask struct {
	task.Task
	Tenant   string
	Sequence int64
}

func encodeTask(t task.Task) ([]byte, error) {
	return json.Marshal(storedTask{Task: t, Tenant: t.Tenant, Sequence: t.Sequence})
}

func decodeTask(data []byte, t *task.Task) error {
	var v storedTask
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*t = v.Task
	t.Tenant, t.Sequence = v.Tenant, v.Sequence
	return nil
}

type currentTask struct {
	Tree        treeTask `gorm:"embedded"`
	ReviewAgent string   `gorm:"size:128;index:idx_task_review_agent"`
}

func (currentTask) TableName() string { return "task_rows" }

func (s *Store) SetReviewAgent(ctx context.Context, tenant, id, agent string) (task.Task, error) {
	return s.updateTask(ctx, tenant, id, func(t *task.Task) { t.ReviewAgent = agent })
}
