package sql

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/lengzhao/taskloom/cap/flow"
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

func waitSourceIndex(db *gorm.DB) error {
	const name = "idx_wait_tenant_source"
	if db.Migrator().HasIndex(&waitEdge{}, name) {
		return nil
	}
	return db.Exec("CREATE INDEX " + name + " ON wait_edges (tenant, source)").Error
}

func (s *Store) DependentPage(ctx context.Context, tenant, target, after string, limit int) (ids []string, err error) {
	err = s.use(ctx, false, func(db *gorm.DB) error {
		return db.Model(&waitEdge{}).Where("tenant = ? AND target = ? AND source > ?", tenant, target, after).Order("source").Limit(limit).Pluck("source", &ids).Error
	})
	return
}

// WaitTargets reads the authoritative, unfiltered wait data, keyed by source.
func (s *Store) WaitTargets(ctx context.Context, tenant string, ids []string) (map[string][]string, error) {
	out := make(map[string][]string, len(ids))
	err := s.use(ctx, false, func(db *gorm.DB) error {
		for batch := range slices.Chunk(ids, 400) {
			keys := make([]string, 0, len(batch))
			sources := make(map[string]string, len(batch))
			for _, id := range batch {
				k := key(tenant, id)
				keys = append(keys, k)
				sources[k] = id
			}
			var rows []waitRow
			if err := db.Where("row_key IN ? AND data IS NOT NULL", keys).Find(&rows).Error; err != nil {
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
				out[sources[r.Key]] = w.Tasks
			}
		}
		return nil
	})
	return out, err
}

// ClearActiveWaits is only for distinct, known active waits under the write lock.
func (s *Store) ClearActiveWaits(ctx context.Context, tenant string, ids []string) error {
	return s.use(ctx, true, func(db *gorm.DB) error {
		for batch := range slices.Chunk(ids, 400) {
			keys := make([]string, 0, len(batch))
			for _, id := range batch {
				keys = append(keys, key(tenant, id))
			}
			r := db.Model(&waitRow{}).Where("row_key IN ? AND data IS NOT NULL", keys).Updates(map[string]any{"data": nil, "version": gorm.Expr("version + 1")})
			if r.Error != nil {
				return r.Error
			}
			if r.RowsAffected != int64(len(batch)) {
				return errors.New("missing active wait")
			}
			if err := db.Where("tenant = ? AND source IN ?", tenant, batch).Delete(&waitEdge{}).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) WaitPhases(ctx context.Context, tenant string, ids []string) (map[string]flow.Phase, error) {
	out := make(map[string]flow.Phase, len(ids))
	err := s.use(ctx, false, func(db *gorm.DB) error {
		for batch := range slices.Chunk(ids, 400) {
			keys := make([]string, 0, len(batch))
			for _, id := range batch {
				keys = append(keys, key(tenant, id))
			}
			var rows []positionRow
			if err := db.Where("row_key IN ?", keys).Find(&rows).Error; err != nil {
				return err
			}
			for _, r := range rows {
				var p flow.Position
				if err := json.Unmarshal(r.Data, &p); err != nil {
					return err
				}
				out[p.TaskID] = p.Status
			}
			for _, id := range batch {
				if _, ok := out[id]; !ok {
					return gorm.ErrRecordNotFound
				}
			}
		}
		return nil
	})
	return out, err
}

func (s *Store) WaitChildren(ctx context.Context, tenant string, ids []string) (out []string, err error) {
	err = s.use(ctx, false, func(db *gorm.DB) error {
		for batch := range slices.Chunk(ids, 400) {
			var children []string
			if err := db.Model(&treeTask{}).Where("tenant = ? AND parent_id IN ?", tenant, batch).Pluck("id", &children).Error; err != nil {
				return err
			}
			out = append(out, children...)
		}
		return nil
	})
	return
}
