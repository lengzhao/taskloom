package sql

import (
	"context"
	"encoding/json"

	"github.com/lengzhao/taskloom/cap/record"
	"github.com/lengzhao/taskloom/cap/taskwait"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Keep a revision after clearing to prevent a stale editor recreating a wait.
type waitRow struct {
	Key     string `gorm:"primaryKey;size:64;column:row_key"`
	Version int64
	Data    []byte
}
type waitEdge struct {
	Tenant string `gorm:"primaryKey;size:128"`
	Target string `gorm:"primaryKey;size:128"`
	Source string `gorm:"primaryKey;size:128"`
}

func (s *Store) WaitState(ctx context.Context, tenant, id string) (out taskwait.State, err error) {
	err = s.use(ctx, false, func(db *gorm.DB) error {
		var r waitRow
		if e := db.Where("row_key = ?", key(tenant, id)).Limit(1).Find(&r).Error; e != nil {
			return e
		}
		out.WaitVersion = r.Version
		if len(r.Data) > 0 {
			return json.Unmarshal(r.Data, &out.Wait)
		}
		return nil
	})
	return
}
func (s *Store) Dependents(ctx context.Context, tenant, id string) (out []string, err error) {
	err = s.use(ctx, false, func(db *gorm.DB) error {
		return db.Model(&waitEdge{}).Where("tenant = ? AND target = ?", tenant, id).Order("source").Pluck("source", &out).Error
	})
	return
}
func (s *Store) ClearWait(ctx context.Context, tenant, id string) error {
	return s.writeWait(ctx, tenant, id, nil)
}
func (s *Store) ReplaceWait(ctx context.Context, tenant, id string, w taskwait.Wait) error {
	return s.writeWait(ctx, tenant, id, &w)
}
func (s *Store) writeWait(ctx context.Context, tenant, id string, w *taskwait.Wait) error {
	old, e := s.WaitState(ctx, tenant, id)
	if e != nil {
		return e
	}
	if old.Wait == nil && w == nil {
		return nil
	}
	return s.use(ctx, true, func(db *gorm.DB) error {
		r := waitRow{Key: key(tenant, id), Version: old.WaitVersion + 1}
		if old.Wait != nil {
			if e := db.Where("tenant = ? AND source = ?", tenant, id).Delete(&waitEdge{}).Error; e != nil {
				return e
			}
		}
		if w != nil {
			b, e := json.Marshal(w)
			if e != nil {
				return e
			}
			r.Data = b
			for _, target := range w.Tasks {
				if e := db.Create(&waitEdge{Tenant: tenant, Source: id, Target: target}).Error; e != nil {
					return e
				}
			}
		}
		return db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&r).Error
	})
}

// Use the persisted dependency list, never a viewer's permission-filtered list.
func releaseEmptyWaits(db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		var rows []waitRow
		if err := tx.Where("data IS NOT NULL").Order("row_key").Find(&rows).Error; err != nil {
			return err
		}
		for _, r := range rows {
			if len(r.Data) == 0 {
				continue
			}
			var w taskwait.Wait
			if err := json.Unmarshal(r.Data, &w); err != nil {
				return err
			}
			if len(w.Tasks) > 0 {
				continue
			}
			var t treeTask
			if err := tx.Select("tenant", "id").Where("row_key = ?", r.Key).Take(&t).Error; err != nil {
				return err
			}
			if err := tx.Model(&r).Updates(map[string]any{"version": r.Version + 1, "data": nil}).Error; err != nil {
				return err
			}
			seq, err := nextSequence(tx)
			if err != nil {
				return err
			}
			if err := tx.Create(&taskEventRow{Tenant: t.Tenant, Resource: t.ID, Sequence: seq, Kind: record.EventTaskChanged, Operation: "wait.released"}).Error; err != nil {
				return err
			}
		}
		return nil
	})
}
