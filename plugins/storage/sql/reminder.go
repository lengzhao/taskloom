package sql

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"time"

	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/notify"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type reminderRow struct {
	Key                                    string `gorm:"primaryKey;size:64;column:row_key"`
	Tenant, TaskID                         string
	ActivityMS, AgentMinutes, OwnerMinutes int64
	NextMS                                 int64 `gorm:"index"`
	ClaimedSeq                             int64
	AgentSeq, OwnerSeq                     int64
}

// Old tasks start at upgrade because retained events may be incomplete.
func seedReminders(db *gorm.DB) error {
	now := time.Now().UnixMilli()
	after := ""
	for {
		var tasks []taskRow
		if err := db.Select("row_key", "tenant", "id").Where("row_key > ?", after).Order("row_key").Limit(200).Find(&tasks).Error; err != nil {
			return err
		}
		if len(tasks) == 0 {
			return nil
		}
		rows := make([]reminderRow, 0, len(tasks))
		for _, t := range tasks {
			after = t.Key
			rows = append(rows, reminderRow{Key: t.Key, Tenant: t.Tenant, TaskID: t.ID, ActivityMS: now})
		}
		if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&rows).Error; err != nil {
			return err
		}
	}
}

// Before notify/007, tasks waiting for questions, review or assignment were
// parked until their next change. Recheck active ones once, without resetting
// activity, delivery sequences or previously recorded thresholds.
func recheckActorReminders(db *gorm.DB) error {
	after := ""
	for {
		var rows []positionRow
		if err := db.Where("row_key > ?", after).Order("row_key").Limit(200).Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		var keys []string
		for _, r := range rows {
			after = r.Key
			var p flow.Position
			if err := json.Unmarshal(r.Data, &p); err != nil {
				return err
			}
			if p.Status == flow.PhaseActive {
				keys = append(keys, r.Key)
			}
		}
		if len(keys) > 0 {
			if err := db.Model(&reminderRow{}).Where("row_key IN ? AND next_ms = ?", keys, int64(math.MaxInt64)).Update("next_ms", 0).Error; err != nil {
				return err
			}
		}
	}
}

func (s *Store) ResetActivity(ctx context.Context, tenant, id string, ms int64) error {
	return s.use(ctx, true, func(db *gorm.DB) error {
		return db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&reminderRow{Key: key(tenant, id), Tenant: tenant, TaskID: id, ActivityMS: ms}).Error
	})
}
func (s *Store) SetAgentSequence(ctx context.Context, tenant, id string, seq int64) error {
	return s.setReminderSequence(ctx, tenant, id, "agent_seq", seq)
}
func (s *Store) SetOwnerSequence(ctx context.Context, tenant, id string, seq int64) error {
	return s.setReminderSequence(ctx, tenant, id, "owner_seq", seq)
}
func (s *Store) setReminderSequence(ctx context.Context, tenant, id, column string, seq int64) error {
	return s.use(ctx, true, func(db *gorm.DB) error {
		r := db.Model(&reminderRow{}).Where("row_key = ?", key(tenant, id)).Update(column, seq)
		if r.Error != nil {
			return r.Error
		}
		if r.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		return nil
	})
}

func (s *Store) DueClocks(ctx context.Context, beforeMS, inactiveByMS int64, after string, limit int) ([]string, error) {
	var keys []string
	err := s.use(ctx, false, func(db *gorm.DB) error {
		return db.Model(&reminderRow{}).Where("next_ms <= ? AND activity_ms <= ? AND row_key > ?", beforeMS, inactiveByMS, after).Order("row_key").Limit(limit).Pluck("row_key", &keys).Error
	})
	return keys, err
}

func (s *Store) ClockForUpdate(ctx context.Context, k string) (notify.Clock, error) {
	var r reminderRow
	err := s.use(ctx, true, func(db *gorm.DB) error { return db.First(&r, "row_key = ?", k).Error })
	return notify.Clock{Tenant: r.Tenant, TaskID: r.TaskID, ActivityMS: r.ActivityMS, AgentMinutes: r.AgentMinutes, OwnerMinutes: r.OwnerMinutes}, err
}

func (s *Store) SaveClock(ctx context.Context, c notify.Clock, next int64) error {
	return s.use(ctx, true, func(db *gorm.DB) error {
		return db.Model(&reminderRow{}).Where("row_key = ?", key(c.Tenant, c.TaskID)).Updates(map[string]any{"agent_minutes": c.AgentMinutes, "owner_minutes": c.OwnerMinutes, "next_ms": next}).Error
	})
}

func (s *Store) ReminderSequences(ctx context.Context, tenant string, ids []string) (map[int64]bool, error) {
	current := make(map[int64]bool, len(ids))
	err := s.use(ctx, false, func(db *gorm.DB) error {
		for batch := range slices.Chunk(ids, 400) {
			keys := make([]string, 0, len(batch))
			for _, id := range batch {
				keys = append(keys, key(tenant, id))
			}
			var rows []reminderRow
			if err := db.Select("agent_seq", "owner_seq").Where("row_key IN ?", keys).Find(&rows).Error; err != nil {
				return err
			}
			if len(rows) != len(keys) {
				return gorm.ErrRecordNotFound
			}
			for _, r := range rows {
				current[r.AgentSeq] = true
				current[r.OwnerSeq] = true
			}
		}
		return nil
	})
	return current, err
}

func (s *Store) ClaimOwnerReminder(ctx context.Context, tenant, id string, seq int64) (bool, error) {
	var claimed bool
	err := s.Do(ctx, func(tx context.Context) error {
		return s.use(tx, true, func(db *gorm.DB) error {
			result := db.Model(&reminderRow{}).Where("row_key = ? AND owner_seq = ? AND claimed_seq < ?", key(tenant, id), seq, seq).Update("claimed_seq", seq)
			claimed = result.RowsAffected == 1
			return result.Error
		})
	})
	return claimed, err
}
