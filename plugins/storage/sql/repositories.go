package sql

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/record"
	"gorm.io/gorm"
)

func key(parts ...string) string {
	b, _ := json.Marshal(parts)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
func randomID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("random source unavailable")
	}
	return hex.EncodeToString(b[:])
}
func toPrincipal(r principalRow) identity.Principal {
	return identity.Principal{Tenant: r.Tenant, ID: r.Subject, Kind: r.Kind, OwnerID: r.OwnerID}
}
func (s *Store) CreatePrincipal(ctx context.Context, p identity.Principal) error {
	return s.use(ctx, true, func(db *gorm.DB) error {
		return db.Create(&principalRecord{Key: key(p.Tenant, p.ID), Tenant: p.Tenant, Subject: p.ID, Kind: p.Kind, OwnerID: p.OwnerID, Name: p.Name}).Error
	})
}
func (s *Store) Resolve(ctx context.Context, tenant, id string) (identity.Principal, error) {
	var row principalRecord
	err := s.use(ctx, false, func(db *gorm.DB) error { return db.First(&row, "row_key = ?", key(tenant, id)).Error })
	return identity.Principal{Tenant: row.Tenant, ID: row.Subject, Kind: row.Kind, OwnerID: row.OwnerID, Name: row.Name}, err
}
func (s *Store) RenamePrincipal(ctx context.Context, tenant, subject, name string) error {
	return s.use(ctx, true, func(db *gorm.DB) error {
		r := db.Model(&principalRecord{}).Where("row_key = ?", key(tenant, subject)).Update("name", name)
		if r.Error != nil {
			return r.Error
		}
		if r.RowsAffected == 1 {
			return nil
		}
		// MySQL reports changed, not matched, rows: an unchanged name affects
		// none, so tell "same name" apart from "no such principal".
		var n int64
		if e := db.Model(&principalRecord{}).Where("row_key = ?", key(tenant, subject)).Count(&n).Error; e != nil {
			return e
		}
		if n != 1 {
			return fault.ErrNotFound
		}
		return nil
	})
}
func (s *Store) SaveCredential(ctx context.Context, c identity.Credential) error {
	return s.use(ctx, true, func(db *gorm.DB) error {
		return db.Create(&sessionRecord{ParentCredentialID: c.ParentCredentialID, ID: c.ID, PrincipalKey: key(c.Principal.Tenant, c.Principal.ID), Digest: c.Digest, ExpiresAt: c.ExpiresAt, Revoked: c.Revoked, Session: c.Session}).Error
	})
}
func (s *Store) FindCredential(ctx context.Context, digest string) (identity.Credential, error) {
	var row sessionRecord
	err := s.use(ctx, false, func(db *gorm.DB) error { return db.Preload("Principal").First(&row, "digest = ?", digest).Error })
	p := toPrincipal(row.Principal)
	if err == nil && row.ParentCredentialID != "" {
		if p.Kind != "agent" || p.OwnerID == "" {
			return identity.Credential{}, identity.ErrUnauthenticated
		}
		parent := identity.Principal{ID: p.OwnerID, Tenant: p.Tenant, CredentialID: row.ParentCredentialID}
		if _, e := s.PersonalExpiry(ctx, parent); e != nil {
			return identity.Credential{}, e
		}
		for _, subject := range []string{p.OwnerID, p.ID} {
			m, e := s.GetMember(ctx, p.Tenant, subject)
			if e != nil || !m.Active {
				return identity.Credential{}, identity.ErrUnauthenticated
			}
		}
	}
	return identity.Credential{Session: row.Session, ParentCredentialID: row.ParentCredentialID, ID: row.ID, Principal: p, Digest: row.Digest, ExpiresAt: row.ExpiresAt, Revoked: row.Revoked}, err
}
func (s *Store) RevokeCredential(ctx context.Context, tenant, id string) error {
	return s.changeWrite(ctx, func(db *gorm.DB) error {
		sub := db.Model(&principalRow{}).Select("row_key").Where("tenant = ?", tenant)
		r := db.Model(&credentialRow{}).Where("id = ? AND principal_key IN (?)", id, sub).Update("revoked", true)
		if r.Error != nil {
			return r.Error
		}
		if r.RowsAffected != 1 {
			return fault.ErrNotFound
		}
		return nil
	})
}
func (s *Store) ClaimBootstrap(ctx context.Context) error {
	return s.use(ctx, true, func(db *gorm.DB) error {
		r := db.Model(&coordination{}).Where("id = ? AND bootstrapped = ?", 1, false).Update("bootstrapped", true)
		if r.Error != nil {
			return r.Error
		}
		if r.RowsAffected != 1 {
			return fault.ErrConflict
		}
		return nil
	})
}
func receiptKey(k record.RequestKey) string { return key(k.Tenant, k.Subject, k.Operation, k.Key) }
func (s *Store) FindReceipt(ctx context.Context, k record.RequestKey) (record.Receipt, error) {
	var r receiptRecord
	err := s.use(ctx, false, func(db *gorm.DB) error { return db.First(&r, "row_key = ?", receiptKey(k)).Error })
	return record.Receipt{RequestKey: k, Digest: r.Digest, Result: r.Result}, err
}
func (s *Store) SaveReceipt(ctx context.Context, r record.Receipt) error {
	return s.use(ctx, true, func(db *gorm.DB) error {
		return db.Create(&receiptRecord{Key: receiptKey(r.RequestKey), Digest: r.Digest, Result: r.Result}).Error
	})
}
func (s *Store) AppendAudit(ctx context.Context, a record.Audit) error {
	if a.ID == "" {
		a.ID = randomID()
	}
	return s.use(ctx, true, func(db *gorm.DB) error {
		return db.Create(&auditRow{ID: a.ID, Tenant: a.Tenant, Subject: a.Subject, Operation: a.Operation, Resource: a.Resource, Outcome: a.Outcome, Reason: a.Reason, OwnerID: a.OwnerID, CredentialID: a.CredentialID}).Error
	})
}
func (s *Store) ListAudit(ctx context.Context, tenant string, limit int) ([]record.Audit, error) {
	out := []record.Audit{}
	e := s.use(ctx, false, func(db *gorm.DB) error {
		var rows []auditRow
		if e := db.Where("tenant = ?", tenant).Order("created_at DESC").Limit(limit).Find(&rows).Error; e != nil {
			return e
		}
		for _, r := range rows {
			out = append(out, record.Audit{ID: r.ID, Tenant: r.Tenant, Subject: r.Subject, Operation: r.Operation, Resource: r.Resource, Outcome: r.Outcome, Reason: r.Reason, OwnerID: r.OwnerID, CredentialID: r.CredentialID, At: r.CreatedAt})
		}
		return nil
	})
	return out, e
}
func (s *Store) AppendEvent(ctx context.Context, e record.Event) error {
	_, _, err := s.AppendStampedEvent(ctx, e)
	return err
}

func (s *Store) AppendStampedEvent(ctx context.Context, e record.Event) (int64, time.Time, error) {
	var row taskEventRow
	err := s.changeWrite(ctx, func(db *gorm.DB) error {
		seq, err := nextSequence(db)
		if err != nil {
			return err
		}
		if e.Operation == "" {
			o := record.EventOrigin(ctx)
			e.Subject, e.Operation = o.Subject, o.Operation
		}
		row = taskEventRow{Subject: e.Subject, Operation: e.Operation, Sequence: seq, Tenant: e.Tenant, Resource: e.Resource, Kind: e.Kind}
		return db.Create(&row).Error
	})
	return row.Sequence, row.CreatedAt, err
}
func (s *Store) LastEventSequence(ctx context.Context, tenant string) (int64, error) {
	var seq int64
	err := s.use(ctx, false, func(db *gorm.DB) error {
		return db.Model(&taskEventRow{}).Select("COALESCE(MAX(sequence), 0)").Where("tenant = ?", tenant).Row().Scan(&seq)
	})
	return seq, err
}
func (s *Store) ReadEvents(ctx context.Context, tenant string, after int64, limit int) ([]record.Event, error) {
	if limit < 1 || limit > 1000 {
		limit = 100
	}
	var rows []taskEventRow
	err := s.use(ctx, false, func(db *gorm.DB) error {
		return db.Where("tenant = ? AND sequence > ?", tenant, after).Order("sequence ASC").Limit(limit).Find(&rows).Error
	})
	out := make([]record.Event, 0, len(rows))
	for _, r := range rows {
		out = append(out, record.Event{Subject: r.Subject, Operation: r.Operation, Sequence: r.Sequence, Tenant: r.Tenant, Resource: r.Resource, Kind: r.Kind})
	}
	return out, err
}

func (s *Store) RevokeSubjectCredentials(ctx context.Context, tenant, subject string) error {
	return s.changeWrite(ctx, func(db *gorm.DB) error {
		return db.Model(&credentialRow{}).Where("principal_key = ?", key(tenant, subject)).Update("revoked", true).Error
	})
}

// RevokeSubjectSessions revokes only password-login sessions of a subject.
func (s *Store) RevokeSubjectSessions(ctx context.Context, tenant, subject string) error {
	return s.changeWrite(ctx, func(db *gorm.DB) error {
		return db.Model(&credentialRecord{}).Where("principal_key = ? AND session = ?", key(tenant, subject), true).Update("revoked", true).Error
	})
}

// RevokeSubjectIssued revokes only issued credentials of a subject; login sessions stay valid.
func (s *Store) RevokeSubjectIssued(ctx context.Context, tenant, subject string) error {
	return s.changeWrite(ctx, func(db *gorm.DB) error {
		return db.Model(&credentialRecord{}).Where("principal_key = ? AND session = ? AND parent_credential_id = ?", key(tenant, subject), false, "").Update("revoked", true).Error
	})
}

func (s *Store) PrincipalNames(ctx context.Context, tenant, kind, owner, exclude string) ([]string, error) {
	var names []string
	err := s.use(ctx, false, func(db *gorm.DB) error {
		q := db.Model(&principalRecord{}).Where("tenant = ? AND kind = ? AND row_key <> ? AND name <> ''", tenant, kind, key(tenant, exclude))
		if kind == "agent" {
			q = q.Where("owner_id = ?", owner)
		}
		return q.Pluck("name", &names).Error
	})
	return names, err
}

func (s *Store) PersonalExpiry(ctx context.Context, p identity.Principal) (time.Time, error) {
	var row sessionRecord
	err := s.use(ctx, false, func(db *gorm.DB) error {
		return db.Select("expires_at").Where("id = ? AND principal_key = ? AND session = ? AND parent_credential_id = ? AND revoked = ?", p.CredentialID, key(p.Tenant, p.ID), false, "", false).Take(&row).Error
	})
	if err != nil {
		return time.Time{}, err
	}
	if !row.ExpiresAt.After(time.Now()) {
		return time.Time{}, identity.ErrUnauthenticated
	}
	return row.ExpiresAt, nil
}

func (s *Store) RenewAgentSession(ctx context.Context, p identity.Principal, parent, id string, until time.Time) error {
	return s.changeWrite(ctx, func(db *gorm.DB) error {
		var row sessionRecord
		if err := db.Where("id = ? AND principal_key = ? AND parent_credential_id = ? AND revoked = ?", id, key(p.Tenant, p.ID), parent, false).Take(&row).Error; err != nil {
			return err
		}
		if parent == "" || !row.ExpiresAt.After(time.Now()) {
			return fault.ErrNotFound
		}
		return db.Model(&row).Update("expires_at", until).Error
	})
}
