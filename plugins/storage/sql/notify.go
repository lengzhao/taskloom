package sql

import (
	"context"
	"encoding/json"
	"errors"
	"time"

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

// notifyTopicsStartRow is the event sequence a tenant's topics started from.
type notifyTopicsStartRow struct {
	Tenant   string `gorm:"primaryKey;size:128"`
	Sequence int64
}

type notifyChatRow struct {
	Key       string `gorm:"primaryKey;size:64;column:row_key"`
	Tenant    string `gorm:"size:128"`
	ProjectID string `gorm:"size:128"`
	ChatID    string
	Name      string
	Members   string // JSON array of Subjects
}
type notifyTopicRow struct {
	Key           string `gorm:"primaryKey;size:64;column:row_key"`
	Tenant        string `gorm:"size:128;index:idx_notify_topic_dirty,priority:1"`
	TaskID        string `gorm:"size:128"`
	ProjectID     string
	ChatID        string
	RootMessageID string
	Status        string
	Mirrored      int64
	Skipped       int
	RefreshedAt   int64 // Unix seconds; 0 when never refreshed
	Dirty         bool  `gorm:"index:idx_notify_topic_dirty,priority:2"`
	Frozen        bool
}

// notifyTopicRootIndex finds a topic by its root message (a reply in it).
type notifyTopicRootIndex struct {
	Tenant        string `gorm:"size:128;index:idx_notify_topic_root,priority:1"`
	RootMessageID string `gorm:"size:128;index:idx_notify_topic_root,priority:2"`
}

func (notifyTopicRootIndex) TableName() string { return "notify_topic_rows" }

// notifyDeliveryMessageIndex finds a delivery by its card (a quoted reply).
type notifyDeliveryMessageIndex struct {
	Tenant    string `gorm:"size:128;index:idx_notify_delivery_message,priority:1"`
	MessageID string `gorm:"size:128;index:idx_notify_delivery_message,priority:2"`
}

func (notifyDeliveryMessageIndex) TableName() string { return "notify_delivery_rows" }

// notifyOriginRow is one commit written from a chat message.
type notifyOriginRow struct {
	Key       string `gorm:"primaryKey;size:64;column:row_key"`
	Tenant    string `gorm:"size:128"`
	Channel   string `gorm:"size:32"`
	TaskID    string `gorm:"size:128"`
	CommitID  string `gorm:"size:128"`
	MessageID string
}

// Index only fixed-size task identity columns, leaving provider message IDs
// unrestricted while avoiding a scan of other tasks' origins.
type notifyOriginTaskIndex struct {
	Tenant string `gorm:"size:128;index:idx_notify_origin_task,priority:1"`
	TaskID string `gorm:"size:128;index:idx_notify_origin_task,priority:2"`
}

func (notifyOriginTaskIndex) TableName() string { return "notify_origin_rows" }

func toTopic(r notifyTopicRow) notify.TaskTopic {
	t := notify.TaskTopic{Tenant: r.Tenant, TaskID: r.TaskID, ProjectID: r.ProjectID, ChatID: r.ChatID, RootMessageID: r.RootMessageID, Status: r.Status,
		Mirrored: r.Mirrored, Skipped: r.Skipped, Dirty: r.Dirty, Frozen: r.Frozen}
	if r.RefreshedAt != 0 {
		t.RefreshedAt = time.Unix(r.RefreshedAt, 0)
	}
	return t
}

func (s *Store) ProjectChat(ctx context.Context, tenant, projectID string) (notify.ProjectChat, error) {
	var row notifyChatRow
	if e := s.use(ctx, false, func(db *gorm.DB) error {
		return db.First(&row, "row_key = ?", key(tenant, projectID)).Error
	}); e != nil {
		return notify.ProjectChat{}, e
	}
	return toChat(row)
}
func (s *Store) ProjectChats(ctx context.Context, tenant string) ([]notify.ProjectChat, error) {
	var rows []notifyChatRow
	if e := s.use(ctx, false, func(db *gorm.DB) error {
		return db.Where("tenant = ?", tenant).Order("project_id").Find(&rows).Error
	}); e != nil {
		return nil, e
	}
	out := make([]notify.ProjectChat, 0, len(rows))
	for _, r := range rows {
		c, e := toChat(r)
		if e != nil {
			return nil, e
		}
		out = append(out, c)
	}
	return out, nil
}

func toChat(row notifyChatRow) (notify.ProjectChat, error) {
	c := notify.ProjectChat{Tenant: row.Tenant, ProjectID: row.ProjectID, ChatID: row.ChatID, Name: row.Name}
	if row.Members != "" {
		if e := json.Unmarshal([]byte(row.Members), &c.Members); e != nil {
			return notify.ProjectChat{}, e
		}
	}
	return c, nil
}
func (s *Store) SaveProjectChat(ctx context.Context, c notify.ProjectChat) error {
	members, e := json.Marshal(c.Members)
	if e != nil {
		return e
	}
	if len(c.Members) == 0 {
		members = nil
	}
	return s.Do(ctx, func(tx context.Context) error {
		return s.use(tx, true, func(db *gorm.DB) error {
			return db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&notifyChatRow{
				Key: key(c.Tenant, c.ProjectID), Tenant: c.Tenant, ProjectID: c.ProjectID, ChatID: c.ChatID, Name: c.Name, Members: string(members)}).Error
		})
	})
}
func (s *Store) TaskTopic(ctx context.Context, tenant, taskID string) (notify.TaskTopic, error) {
	var row notifyTopicRow
	e := s.use(ctx, false, func(db *gorm.DB) error {
		return db.First(&row, "row_key = ?", key(tenant, taskID)).Error
	})
	if e != nil {
		return notify.TaskTopic{}, e
	}
	return toTopic(row), nil
}
func (s *Store) SaveTaskTopic(ctx context.Context, t notify.TaskTopic) error {
	var at int64
	if !t.RefreshedAt.IsZero() {
		at = t.RefreshedAt.Unix()
	}
	return s.Do(ctx, func(tx context.Context) error {
		return s.use(tx, true, func(db *gorm.DB) error {
			return db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&notifyTopicRow{
				Key: key(t.Tenant, t.TaskID), Tenant: t.Tenant, TaskID: t.TaskID, ProjectID: t.ProjectID, ChatID: t.ChatID, RootMessageID: t.RootMessageID, Status: t.Status,
				Mirrored: t.Mirrored, Skipped: t.Skipped, RefreshedAt: at, Dirty: t.Dirty, Frozen: t.Frozen}).Error
		})
	})
}
func (s *Store) DirtyTopics(ctx context.Context, tenant string) ([]notify.TaskTopic, error) {
	var rows []notifyTopicRow
	e := s.use(ctx, false, func(db *gorm.DB) error {
		return db.Where("tenant = ? AND dirty = ? AND frozen = ?", tenant, true, false).Order("task_id").Find(&rows).Error
	})
	out := make([]notify.TaskTopic, 0, len(rows))
	for _, r := range rows {
		out = append(out, toTopic(r))
	}
	return out, e
}

func (s *Store) TaskTopicByRoot(ctx context.Context, tenant, rootMessageID string) (notify.TaskTopic, error) {
	var row notifyTopicRow
	e := s.use(ctx, false, func(db *gorm.DB) error {
		return db.First(&row, "tenant = ? AND root_message_id = ?", tenant, rootMessageID).Error
	})
	if e != nil {
		return notify.TaskTopic{}, e
	}
	return toTopic(row), nil
}
func (s *Store) DeliveryByMessage(ctx context.Context, tenant, messageID string) (notify.Delivery, error) {
	var row notifyDeliveryRow
	if messageID == "" {
		return notify.Delivery{}, fault.ErrNotFound
	}
	e := s.use(ctx, false, func(db *gorm.DB) error {
		return db.First(&row, "tenant = ? AND message_id = ?", tenant, messageID).Error
	})
	return toDelivery(row), e
}
func (s *Store) SaveChatOrigin(ctx context.Context, o notify.ChatOrigin) error {
	return s.Do(ctx, func(tx context.Context) error {
		return s.use(tx, true, func(db *gorm.DB) error {
			return db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&notifyOriginRow{
				Key: key(o.Tenant, o.TaskID, o.CommitID), Tenant: o.Tenant, Channel: o.Channel, TaskID: o.TaskID, CommitID: o.CommitID, MessageID: o.MessageID}).Error
		})
	})
}
func (s *Store) ChatOrigin(ctx context.Context, tenant, taskID, commitID string) (notify.ChatOrigin, error) {
	var row notifyOriginRow
	e := s.use(ctx, false, func(db *gorm.DB) error {
		return db.First(&row, "row_key = ?", key(tenant, taskID, commitID)).Error
	})
	return notify.ChatOrigin{Tenant: row.Tenant, Channel: row.Channel, TaskID: row.TaskID, CommitID: row.CommitID, MessageID: row.MessageID}, e
}

func (s *Store) ChatOriginByMessage(ctx context.Context, tenant, taskID, channel, messageID string) (notify.ChatOrigin, error) {
	var row notifyOriginRow
	e := s.use(ctx, false, func(db *gorm.DB) error {
		return db.First(&row, "tenant = ? AND task_id = ? AND channel = ? AND message_id = ?", tenant, taskID, channel, messageID).Error
	})
	return notify.ChatOrigin{Tenant: row.Tenant, Channel: row.Channel, TaskID: row.TaskID, CommitID: row.CommitID, MessageID: row.MessageID}, e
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

func (s *Store) TopicsStart(ctx context.Context, tenant string) (int64, bool, error) {
	var row notifyTopicsStartRow
	e := s.use(ctx, false, func(db *gorm.DB) error { return db.First(&row, "tenant = ?", tenant).Error })
	if e != nil {
		if isNotFound(e) {
			return 0, false, nil
		}
		return 0, false, e
	}
	return row.Sequence, true, nil
}
func (s *Store) SetTopicsStart(ctx context.Context, tenant string, seq int64) error {
	return s.Do(ctx, func(tx context.Context) error {
		return s.use(tx, true, func(db *gorm.DB) error {
			return db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&notifyTopicsStartRow{Tenant: tenant, Sequence: seq}).Error
		})
	})
}

func isNotFound(err error) bool { return errors.Is(err, fault.ErrNotFound) }
