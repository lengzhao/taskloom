package sql

import (
	"context"
	"errors"

	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/notify"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var _ notify.Store = (*Store)(nil)

type notifyDeliveryRow struct {
	Key       string `gorm:"primaryKey;size:64;column:row_key"`
	Tenant    string `gorm:"size:128"`
	Subject   string `gorm:"size:128"`
	TaskID    string `gorm:"size:128;index"`
	Role      string
	Object    string
	MessageID string
}
type notifyCursorRow struct {
	Tenant   string `gorm:"primaryKey;size:128"`
	Sequence int64
}

func toDelivery(r notifyDeliveryRow) notify.Delivery {
	return notify.Delivery{Tenant: r.Tenant, Subject: r.Subject, TaskID: r.TaskID, Role: r.Role, Object: r.Object, MessageID: r.MessageID}
}

func (s *Store) Delivery(ctx context.Context, tenant, subject, taskID string) (notify.Delivery, error) {
	var row notifyDeliveryRow
	e := s.use(ctx, false, func(db *gorm.DB) error {
		return db.First(&row, "row_key = ?", key(tenant, subject, taskID)).Error
	})
	return toDelivery(row), e
}
func (s *Store) TaskDeliveries(ctx context.Context, tenant, taskID string) ([]notify.Delivery, error) {
	var rows []notifyDeliveryRow
	e := s.use(ctx, false, func(db *gorm.DB) error {
		return db.Where("tenant = ? AND task_id = ?", tenant, taskID).Order("subject").Find(&rows).Error
	})
	out := make([]notify.Delivery, 0, len(rows))
	for _, r := range rows {
		out = append(out, toDelivery(r))
	}
	return out, e
}
func (s *Store) DeliveryTasks(ctx context.Context, tenant string) ([]string, error) {
	out := []string{}
	e := s.use(ctx, false, func(db *gorm.DB) error {
		return db.Model(&notifyDeliveryRow{}).Where("tenant = ?", tenant).Distinct().Order("task_id").Pluck("task_id", &out).Error
	})
	return out, e
}
func (s *Store) SaveDelivery(ctx context.Context, d notify.Delivery) error {
	return s.Do(ctx, func(tx context.Context) error {
		return s.use(tx, true, func(db *gorm.DB) error {
			return db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&notifyDeliveryRow{
				Key: key(d.Tenant, d.Subject, d.TaskID), Tenant: d.Tenant, Subject: d.Subject, TaskID: d.TaskID, Role: d.Role, Object: d.Object, MessageID: d.MessageID}).Error
		})
	})
}
func (s *Store) DeleteDelivery(ctx context.Context, tenant, subject, taskID string) error {
	return s.Do(ctx, func(tx context.Context) error {
		return s.use(tx, true, func(db *gorm.DB) error {
			return db.Delete(&notifyDeliveryRow{}, "row_key = ?", key(tenant, subject, taskID)).Error
		})
	})
}
func (s *Store) NotifyCursor(ctx context.Context, tenant string) (int64, bool, error) {
	var row notifyCursorRow
	e := s.use(ctx, false, func(db *gorm.DB) error { return db.First(&row, "tenant = ?", tenant).Error })
	if e != nil {
		if isNotFound(e) {
			return 0, false, nil
		}
		return 0, false, e
	}
	return row.Sequence, true, nil
}
func (s *Store) SetNotifyCursor(ctx context.Context, tenant string, seq int64) error {
	return s.Do(ctx, func(tx context.Context) error {
		return s.use(tx, true, func(db *gorm.DB) error {
			return db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&notifyCursorRow{Tenant: tenant, Sequence: seq}).Error
		})
	})
}

func isNotFound(err error) bool { return errors.Is(err, fault.ErrNotFound) }
