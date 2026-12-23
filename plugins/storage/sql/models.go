package sql

import "time"

type coordination struct {
	ID           int `gorm:"primaryKey;autoIncrement:false"`
	Sequence     int64
	Bootstrapped bool
}
type migrationRecord struct {
	ID       string `gorm:"primaryKey;size:128"`
	Checksum string `gorm:"size:64"`
	Complete bool
}
type principalRow struct {
	Key     string `gorm:"primaryKey;size:64;column:row_key"`
	Tenant  string `gorm:"size:128;not null"`
	Subject string `gorm:"size:128;not null"`
	Kind    string `gorm:"size:16;not null"`
	OwnerID string `gorm:"size:128"`
}

// principalRecord is the current principal model; principalRow stays frozen
// for identity/001. Principals stored before identity/003 have no name.
type principalRecord struct {
	Key     string `gorm:"primaryKey;size:64;column:row_key"`
	Tenant  string `gorm:"size:128;not null"`
	Subject string `gorm:"size:128;not null"`
	Kind    string `gorm:"size:16;not null"`
	OwnerID string `gorm:"size:128"`
	Name    string `gorm:"size:256;not null;default:''"`
}

func (principalRecord) TableName() string { return "principal_rows" }

type credentialRow struct {
	ID           string       `gorm:"primaryKey;size:128"`
	PrincipalKey string       `gorm:"size:64;not null;index"`
	Principal    principalRow `gorm:"foreignKey:PrincipalKey;references:Key;constraint:OnDelete:RESTRICT"`
	Digest       string       `gorm:"size:64;uniqueIndex;not null"`
	ExpiresAt    time.Time
	Revoked      bool
}

// credentialRecord is the current credential model; credentialRow stays frozen
// for identity/001. Credentials stored before identity/002 count as issued, not
// sessions: any session among them expires within an hour.
type credentialRecord struct {
	ID           string `gorm:"primaryKey;size:128"`
	PrincipalKey string `gorm:"size:64;not null;index"`
	Digest       string `gorm:"size:64;uniqueIndex;not null"`
	ExpiresAt    time.Time
	Revoked      bool
	Session      bool `gorm:"not null;default:false"`
}

func (credentialRecord) TableName() string { return "credential_rows" }

// credentialRecord remains frozen for identity/002.
type sessionRecord struct {
	ID                 string       `gorm:"primaryKey;size:128"`
	PrincipalKey       string       `gorm:"size:64;not null;index"`
	Principal          principalRow `gorm:"foreignKey:PrincipalKey;references:Key;constraint:OnDelete:RESTRICT"`
	Digest             string       `gorm:"size:64;uniqueIndex;not null"`
	ExpiresAt          time.Time
	Revoked            bool
	Session            bool   `gorm:"not null;default:false"`
	ParentCredentialID string `gorm:"size:128;not null;default:'';index"`
}

func (sessionRecord) TableName() string { return "credential_rows" }

type receiptRow struct {
	Key    string `gorm:"primaryKey;size:64;column:row_key"`
	Digest string `gorm:"size:64"`
	Result []byte
}

// receiptRecord is the current receipt model; receiptRow stays frozen as the
// command/001 definition. CreatedAt (added by command/002) bounds retention.
type receiptRecord struct {
	Key       string `gorm:"primaryKey;size:64;column:row_key"`
	Digest    string `gorm:"size:64"`
	Result    []byte
	CreatedAt time.Time `gorm:"index:idx_receipt_created"`
}

func (receiptRecord) TableName() string { return "receipt_rows" }

// An index-only view of an existing table: AutoMigrate adds the named index
// and, with column types matching the frozen row, alters nothing else. The
// audit index is created by DDL instead (see auditTimeIndexDDL): its tenant
// column is TEXT on MySQL, which needs a prefix length.
type commitSequenceIndex struct {
	TaskKey  string `gorm:"size:64;index:idx_commit_task_sequence,priority:1"`
	Sequence int64  `gorm:"index:idx_commit_task_sequence,priority:2"`
}

func (commitSequenceIndex) TableName() string { return "commit_rows" }

type auditRow struct {
	OwnerID, CredentialID                                 string
	ID                                                    string `gorm:"primaryKey;size:128"`
	Tenant, Subject, Operation, Resource, Outcome, Reason string
	CreatedAt                                             time.Time
}

// eventRow is frozen for the command/001 migration checksum.
type eventRow struct {
	Sequence       int64  `gorm:"primaryKey;autoIncrement:false;index:idx_event_tenant_sequence,priority:2"`
	Tenant         string `gorm:"size:128;index:idx_event_tenant_sequence,priority:1"`
	Resource, Kind string
	CreatedAt      time.Time
}

type taskEventRow struct {
	Subject, Operation string
	Sequence           int64  `gorm:"primaryKey;autoIncrement:false;index:idx_event_tenant_sequence,priority:2"`
	Tenant             string `gorm:"size:128;index:idx_event_tenant_sequence,priority:1"`
	Resource, Kind     string
	CreatedAt          time.Time
}

func (taskEventRow) TableName() string { return "event_rows" }
