package sql

import (
	"context"
	"time"

	"github.com/lengzhao/taskloom/cap/notify"
	"github.com/lengzhao/taskloom/cap/record"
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

func trackReminder(db *gorm.DB, e taskEventRow) error {
	k := key(e.Tenant, e.Resource)
	switch e.Kind {
	case record.EventTaskChanged:
		return db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&reminderRow{Key: k, Tenant: e.Tenant, TaskID: e.Resource, ActivityMS: e.CreatedAt.UnixMilli()}).Error
	case record.EventAgentReminder, record.EventOwnerReminder:
		column := "agent_seq"
		if e.Kind == record.EventOwnerReminder {
			column = "owner_seq"
		}
		return db.Model(&reminderRow{}).Where("row_key = ?", k).Update(column, e.Sequence).Error
	}
	return nil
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

// Preserve cursor progress even for superseded reminders.
func (s *Store) currentReminder(ctx context.Context, e taskEventRow) (bool, error) {
	var r reminderRow
	err := s.use(ctx, false, func(db *gorm.DB) error { return db.First(&r, "row_key = ?", key(e.Tenant, e.Resource)).Error })
	return e.Sequence == r.AgentSeq || e.Sequence == r.OwnerSeq, err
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
