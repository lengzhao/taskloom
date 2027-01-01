package sql

import (
	"context"
	"encoding/json"
	"strings"

	az "github.com/lengzhao/taskloom/cap/authorization"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type memberRow struct {
	Key                   string `gorm:"primaryKey;size:64;column:row_key"`
	Tenant, Subject, Role string
	Active                bool
}

// Keep memberRow frozen for membership/001 and role/activation upserts.
type memberRecord struct {
	Key                   string `gorm:"primaryKey;size:64;column:row_key"`
	Tenant, Subject, Role string
	Active                bool
	Description           string `gorm:"size:500;not null;default:''"`
	DescriptionVersion    int64  `gorm:"not null;default:0"`
}

func (memberRecord) TableName() string { return "member_rows" }

func (s *Store) UpdateDescription(ctx context.Context, tenant, subject, description string, version int64) (bool, error) {
	var updated bool
	err := s.use(ctx, true, func(db *gorm.DB) error {
		result := db.Model(&memberRecord{}).Where("row_key = ? AND active = ? AND role IN ? AND description_version = ?", key(tenant, subject), true, []string{"member", "admin"}, version).
			Updates(map[string]any{"description": description, "description_version": gorm.Expr("description_version + 1")})
		updated = result.RowsAffected == 1
		return result.Error
	})
	return updated, err
}

type participantRow struct {
	Key                     string `gorm:"primaryKey;size:64;column:row_key"`
	Tenant, TaskID, Subject string
}

// participantRecord is the current participant model; participantRow stays
// frozen as the membership/001 definition. AddedBy is added by membership/002:
// who explicitly added the participant, "" for every other way of joining.
type participantRecord struct {
	Key                     string `gorm:"primaryKey;size:64;column:row_key"`
	Tenant, TaskID, Subject string
	AddedBy                 string `gorm:"size:128"`
}

func (participantRecord) TableName() string { return "participant_rows" }

func (s *Store) GetMember(ctx context.Context, tenant, subject string) (az.Member, error) {
	var row memberRow
	e := s.use(ctx, false, func(db *gorm.DB) error { return db.First(&row, "row_key = ?", key(tenant, subject)).Error })
	return az.Member{Tenant: row.Tenant, Subject: row.Subject, Role: row.Role, Active: row.Active}, e
}
func (s *Store) SetMember(ctx context.Context, m az.Member) error {
	return s.use(ctx, true, func(db *gorm.DB) error {
		return db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&memberRow{Key: key(m.Tenant, m.Subject), Tenant: m.Tenant, Subject: m.Subject, Role: m.Role, Active: m.Active}).Error
	})
}
func (s *Store) HasParticipant(ctx context.Context, p az.Participant) (bool, error) {
	var count int64
	e := s.use(ctx, false, func(db *gorm.DB) error {
		return db.Model(&participantRow{}).Where("row_key = ?", key(p.Tenant, p.TaskID, p.Subject)).Count(&count).Error
	})
	return count == 1, e
}
func (s *Store) ListParticipants(ctx context.Context, tenant, taskID string) ([]string, error) {
	out := []string{}
	e := s.use(ctx, false, func(db *gorm.DB) error {
		return db.Model(&participantRow{}).Where("tenant = ? AND task_id = ?", tenant, taskID).Order("subject").Pluck("subject", &out).Error
	})
	return out, e
}
func (s *Store) SetParticipant(ctx context.Context, p az.Participant, present bool) error {
	return s.use(ctx, true, func(db *gorm.DB) error {
		row := participantRecord{Key: key(p.Tenant, p.TaskID, p.Subject), Tenant: p.Tenant, TaskID: p.TaskID, Subject: p.Subject, AddedBy: p.By}
		if !present {
			return db.Delete(&participantRecord{}, "row_key = ?", row.Key).Error
		}
		// Someone already taking part stays as they joined: adding them again
		// is not a new invitation.
		return db.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error
	})
}

func (s *Store) InvitedBy(ctx context.Context, p az.Participant) (string, error) {
	var r participantRecord
	e := s.use(ctx, false, func(db *gorm.DB) error {
		return db.Where("row_key = ?", key(p.Tenant, p.TaskID, p.Subject)).Limit(1).Find(&r).Error
	})
	return r.AddedBy, e
}

// ownedAgents is the one definition of a person's own Agents: active members
// (member or admin) whose principal is an Agent owned by owner.
func ownedAgents(db *gorm.DB, tenant, owner string) *gorm.DB {
	return db.Table("member_rows AS m").
		Joins("JOIN principal_rows AS p ON p.tenant = m.tenant AND p.subject = m.subject").
		Where("m.tenant = ? AND m.active = ? AND m.role IN ? AND p.kind = ? AND p.owner_id = ?", tenant, true, []string{"member", "admin"}, "agent", owner)
}

func (s *Store) AgentsOf(ctx context.Context, tenant, owner string) ([]az.MemberOption, error) {
	out := []az.MemberOption{}
	if owner == "" {
		return out, nil
	}
	e := s.use(ctx, false, func(db *gorm.DB) error {
		return ownedAgents(db, tenant, owner).Select("m.subject, p.name, p.kind, p.owner_id").
			Order("m.subject").Scan(&out).Error
	})
	return out, e
}

func (s *Store) AgentParticipants(ctx context.Context, tenant, taskID, owner string) ([]string, error) {
	out := []string{}
	if owner == "" {
		return out, nil
	}
	e := s.use(ctx, false, func(db *gorm.DB) error {
		return ownedAgents(db, tenant, owner).
			Joins("JOIN participant_rows AS r ON r.tenant = m.tenant AND r.subject = m.subject AND r.task_id = ?", taskID).
			Order("m.subject").Pluck("m.subject", &out).Error
	})
	return out, e
}

func (s *Store) ListActiveMembers(ctx context.Context, tenant string, q az.MemberQuery) ([]az.MemberOption, error) {
	out := []az.MemberOption{}
	kinds := []string{"human", "agent"}
	if q.Kind != "" {
		kinds = []string{q.Kind}
	}
	e := s.use(ctx, false, func(db *gorm.DB) error {
		db = db.Table("member_rows AS m").Select("m.subject, p.name, p.kind, p.owner_id, m.description, m.description_version, m.lark_owner_muted, m.lark_mention_version").
			Joins("JOIN principal_rows AS p ON p.tenant = m.tenant AND p.subject = m.subject").
			Where("m.tenant = ? AND m.active = ? AND m.role IN ? AND p.kind IN ?", tenant, true, []string{"member", "admin"}, kinds)
		if q.Subject != "" {
			db = db.Where("m.subject = ?", q.Subject)
		}
		if q.Search != "" {
			pattern := "%" + likeEscape(strings.ToLower(q.Search)) + "%"
			db = db.Where("(LOWER(m.subject) LIKE ? ESCAPE '\\' OR LOWER(p.name) LIKE ? ESCAPE '\\')", pattern, pattern)
		}
		if q.After != "" {
			db = db.Where("m.subject > ?", q.After)
		}
		if q.Limit > 0 {
			db = db.Limit(q.Limit)
		}
		return db.Order("m.subject").Scan(&out).Error
	})
	return out, e
}

// likeEscape makes a search term match literally inside a LIKE pattern.
func likeEscape(s string) string {
	return strings.NewReplacer("\\", "\\\\", "%", "\\%", "_", "\\_").Replace(s)
}

func (s *Store) ListMembers(ctx context.Context, tenant string) ([]az.DirectoryMember, error) {
	out := []az.DirectoryMember{}
	e := s.use(ctx, false, func(db *gorm.DB) error {
		return db.Table("member_rows AS m").Select("m.subject, p.name, p.kind, p.owner_id, m.role, m.active").
			Joins("JOIN principal_rows AS p ON p.tenant = m.tenant AND p.subject = m.subject").
			Where("m.tenant = ?", tenant).Order("p.kind, m.subject").Scan(&out).Error
	})
	return out, e
}

// ListOwnedAgents is AgentsOf without the active filter: stopped Agents are
// listed too, so their owner can find and reactivate them.
func (s *Store) ListOwnedAgents(ctx context.Context, tenant, owner string) ([]az.DirectoryMember, error) {
	out := []az.DirectoryMember{}
	if owner == "" {
		return out, nil
	}
	e := s.use(ctx, false, func(db *gorm.DB) error {
		return db.Table("member_rows AS m").Select("m.subject, p.name, p.kind, p.owner_id, m.role, m.active, m.description, m.description_version, m.runtime_host as host, m.runtime, m.model, m.effort, m.runtime_version, m.runtime_report").
			Joins("JOIN principal_rows AS p ON p.tenant = m.tenant AND p.subject = m.subject").
			Where("m.tenant = ? AND m.role IN ? AND p.kind = ? AND p.owner_id = ?", tenant, []string{"member", "admin"}, "agent", owner).
			Order("m.subject").Scan(&out).Error
	})
	return out, e
}

type promptRecord struct {
	Key                   string `gorm:"primaryKey;size:64;column:row_key"`
	Tenant, Subject, Role string
	Active                bool
	Description           string `gorm:"size:500;not null;default:''"`
	DescriptionVersion    int64  `gorm:"not null;default:0"`
	Prompt                string `gorm:"type:text"`
	PromptVersion         int64  `gorm:"not null;default:0"`
}

func (promptRecord) TableName() string { return "member_rows" }

func (s *Store) AgentPrompt(ctx context.Context, tenant, subject string) (out az.AgentPrompt, err error) {
	err = s.use(ctx, false, func(db *gorm.DB) error {
		return db.Model(&promptRecord{}).Select("prompt, prompt_version, runtime_host as host, runtime, model, effort, runtime_version, runtime_report").Where("row_key = ? AND active = ? AND role IN ?", key(tenant, subject), true, []string{"member", "admin"}).Take(&out).Error
	})
	return
}
func (s *Store) UpdatePrompt(ctx context.Context, tenant, subject, prompt string, version int64) (bool, error) {
	var updated bool
	err := s.use(ctx, true, func(db *gorm.DB) error {
		result := db.Model(&promptRecord{}).Where("row_key = ? AND active = ? AND role IN ? AND prompt_version = ?", key(tenant, subject), true, []string{"member", "admin"}, version).
			Updates(map[string]any{"prompt": prompt, "prompt_version": gorm.Expr("prompt_version + 1")})
		updated = result.RowsAffected == 1
		return result.Error
	})
	return updated, err
}

// Additive migration. Keep the historical promptRecord unchanged.
type hostRecord struct {
	Key         string `gorm:"primaryKey;size:64;column:row_key"`
	RuntimeHost string `gorm:"size:160;not null;default:''"`
}

func (hostRecord) TableName() string { return "member_rows" }

type runtimeRecord struct {
	Key            string `gorm:"primaryKey;size:64;column:row_key"`
	Runtime        string `gorm:"not null;default:''"`
	Model          string `gorm:"not null;default:''"`
	Effort         string `gorm:"not null;default:''"`
	RuntimeVersion int64  `gorm:"not null;default:0"`
	RuntimeReport  string `gorm:"type:text;not null;default:''"`
}

func (runtimeRecord) TableName() string { return "member_rows" }
func (s *Store) UpdateRuntime(ctx context.Context, tenant, subject string, v az.RuntimeChoice, version int64) (bool, error) {
	return s.runtimeWrite(ctx, tenant, subject, version, map[string]any{"runtime_host": v.Host, "runtime": v.Runtime, "model": v.Model, "effort": v.Effort, "runtime_version": gorm.Expr("runtime_version + 1"), "runtime_report": ""})
}
func (s *Store) ReportRuntime(ctx context.Context, tenant, subject string, obs az.RuntimeObservation, version int64) (bool, error) {
	data, err := json.Marshal(obs)
	if err != nil {
		return false, err
	}
	var ok bool
	err = s.use(ctx, true, func(db *gorm.DB) error {
		q := db.Model(&runtimeRecord{}).Where("row_key = ? AND active = ? AND runtime_version = ? AND runtime <> ''", key(tenant, subject), true, version)
		if obs.Probe {
			q = q.Where("runtime_report = ''")
		}
		if obs.Confirmed {
			q = q.Where("(model = '' OR model = ?) AND (effort = '' OR effort = ?)", obs.Model, obs.Effort)
		}
		r := q.Update("runtime_report", string(data))
		ok = r.RowsAffected == 1
		return r.Error
	})
	return ok, err
}
func (s *Store) runtimeWrite(ctx context.Context, tenant, subject string, version int64, fields map[string]any) (bool, error) {
	var ok bool
	err := s.use(ctx, true, func(db *gorm.DB) error {
		r := db.Model(&runtimeRecord{}).Where("row_key = ? AND active = ? AND runtime_version = ?", key(tenant, subject), true, version).Updates(fields)
		ok = r.RowsAffected == 1
		return r.Error
	})
	return ok, err
}

type mentionRecord struct {
	Key                string `gorm:"primaryKey;size:64;column:row_key"`
	LarkOwnerMuted     bool   `gorm:"not null;default:false"`
	LarkMentionVersion int64  `gorm:"not null;default:0"`
}

func (mentionRecord) TableName() string { return "member_rows" }
func (s *Store) UpdateLarkOwnerMention(ctx context.Context, tenant, subject string, enabled bool, version int64) (bool, error) {
	var updated bool
	err := s.use(ctx, true, func(db *gorm.DB) error {
		r := db.Model(&mentionRecord{}).Where("row_key = ? AND active = ? AND lark_mention_version = ?", key(tenant, subject), true, version).Updates(map[string]any{"lark_owner_muted": !enabled, "lark_mention_version": gorm.Expr("lark_mention_version + 1")})
		updated = r.RowsAffected == 1
		return r.Error
	})
	return updated, err
}
