package sql

import (
	"context"

	"github.com/lengzhao/taskloom/cap/plan"
	"gorm.io/gorm"
)

// linkRow is keyed by the child, so a task can never have two parents.
type linkRow struct {
	Key      string `gorm:"primaryKey;size:64;column:row_key"`
	Tenant   string `gorm:"size:128;not null;index:idx_link_parent,priority:1"`
	ParentID string `gorm:"size:128;not null;index:idx_link_parent,priority:2"`
	ChildID  string `gorm:"size:128;not null"`
	Required bool
}

// task/003 stores the immutable parent on the task itself. linkRow above
// remains frozen for the plan/001 migration only.
type treeTask struct {
	Key      string `gorm:"primaryKey;size:64;column:row_key"`
	Tenant   string `gorm:"size:128;index:idx_task_parent,priority:1"`
	ParentID string `gorm:"size:128;index:idx_task_parent,priority:2"`
	ID       string `gorm:"size:128"`
	Owner    string `gorm:"size:128"`
	Data     []byte
}

func (treeTask) TableName() string { return "task_rows" }

func (s *Store) Children(ctx context.Context, tenant, parentID string) ([]plan.Link, error) {
	var out []plan.Link
	err := s.use(ctx, false, func(db *gorm.DB) error {
		return db.Model(&treeTask{}).Select("tenant, parent_id, id AS child_id").Where("tenant = ? AND parent_id = ?", tenant, parentID).Order("id ASC").Scan(&out).Error
	})
	return out, err
}
