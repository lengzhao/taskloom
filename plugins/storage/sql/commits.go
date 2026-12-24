package sql

import (
	"context"
	"encoding/json"
	"time"

	"github.com/lengzhao/taskloom/cap/acceptance"
	"github.com/lengzhao/taskloom/cap/commit"
	"gorm.io/gorm"
)

type commitRow struct {
	Key      string `gorm:"primaryKey;size:64;column:row_key"`
	TaskKey  string `gorm:"size:64;index;index:idx_commit_ref,priority:1"`
	Sequence int64
	// Kind and RefID are copied out of Data so verdicts can be found by the result they refer to.
	Kind  string `gorm:"size:32"`
	RefID string `gorm:"size:128;index:idx_commit_ref,priority:2"`
	Data  []byte
}

func (s *Store) Append(ctx context.Context, c commit.Commit) error {
	return s.use(ctx, true, func(db *gorm.DB) error {
		var parent taskRow
		if err := db.First(&parent, "row_key = ?", key(c.Tenant, c.TaskID)).Error; err != nil {
			return err
		}
		if c.RefID != "" {
			var ref commitRow
			if err := db.First(&ref, "row_key = ?", key(c.Tenant, c.TaskID, c.RefID)).Error; err != nil {
				return err
			}
		}
		if err := referenceFiles(db, c.Tenant, c.TaskID, c.Author, c.Files); err != nil {
			return err
		}
		seq, err := nextSequence(db)
		if err != nil {
			return err
		}
		c.TaskSequence = 0 // derived on timeline reads only
		c.Sequence = seq
		c.CreatedAt = time.Now().UTC()
		data, err := json.Marshal(c)
		if err != nil {
			return err
		}
		return db.Create(&commitRow{Key: key(c.Tenant, c.TaskID, c.ID), TaskKey: parent.Key, Sequence: c.Sequence, Kind: c.Kind, RefID: c.RefID, Data: data}).Error
	})
}
func (s *Store) Get(ctx context.Context, tenant, taskID, id string) (commit.Commit, error) {
	var c commit.Commit
	err := s.use(ctx, false, func(db *gorm.DB) error {
		var row commitRow
		if err := db.First(&row, "row_key = ?", key(tenant, taskID, id)).Error; err != nil {
			return err
		}
		return unmarshalCommit(row.Data, tenant, &c)
	})
	return c, err
}
func (s *Store) Last(ctx context.Context, tenant, taskID string) (commit.Commit, error) {
	var c commit.Commit
	err := s.use(ctx, false, func(db *gorm.DB) error {
		var row commitRow
		if err := db.Where("task_key = ?", key(tenant, taskID)).Order("sequence DESC").First(&row).Error; err != nil {
			return err
		}
		return unmarshalCommit(row.Data, tenant, &c)
	})
	return c, err
}
func (s *Store) List(ctx context.Context, tenant, taskID string, after int64, limit int) ([]commit.Commit, error) {
	return s.listPage(ctx, tenant, taskID, after, 0, limit)
}

func (s *Store) AfterTask(ctx context.Context, tenant, taskID string, position int64, limit int) ([]commit.Commit, error) {
	return s.listPage(ctx, tenant, taskID, 0, position, limit)
}

// A scalar subquery counts the immutable prefix once in the page snapshot.
// Keep the count out of commitRow so it never becomes a stored column.
type timelineRow struct {
	Data   []byte
	Prefix int64
}

func (s *Store) listPage(ctx context.Context, tenant, taskID string, after, position int64, limit int) ([]commit.Commit, error) {
	if limit < 1 || limit > 500 {
		limit = 100
	}
	out := []commit.Commit{}
	err := s.use(ctx, false, func(db *gorm.DB) error {
		var rows []timelineRow
		if int64(int(position)) != position {
			return nil
		}
		k := key(tenant, taskID)
		q := db.Model(&commitRow{}).Where("task_key = ? AND sequence > ?", k, after).Select("data")
		if after > 0 {
			prefix := db.Model(&commitRow{}).Where("task_key = ? AND sequence <= ?", k, after).Select("COUNT(*)")
			q = q.Select("data, (?) AS prefix", prefix)
		}
		if err := q.Offset(int(position)).Order("sequence ASC").Limit(limit).Find(&rows).Error; err != nil {
			return err
		}
		if after > 0 && len(rows) > 0 {
			position = rows[0].Prefix
		}
		for _, row := range rows {
			var c commit.Commit
			if err := unmarshalCommit(row.Data, tenant, &c); err != nil {
				return err
			}
			position++
			c.TaskSequence = position
			out = append(out, c)
		}
		return nil
	})
	return out, err
}

// Before reads the page of commits just below a sequence (0: the newest),
// returned oldest first.
func (s *Store) Before(ctx context.Context, tenant, taskID string, before int64, limit int) ([]commit.Commit, error) {
	if limit < 1 || limit > 501 {
		limit = 100
	}
	out := []commit.Commit{}
	err := s.use(ctx, false, func(db *gorm.DB) error {
		q := db.Model(&commitRow{}).Where("task_key = ?", key(tenant, taskID))
		if before > 0 {
			q = q.Where("sequence < ?", before)
		}
		var rows []timelineRow
		prefix := q.Session(&gorm.Session{}).Select("COUNT(*)")
		if err := q.Select("data, (?) AS prefix", prefix).Order("sequence DESC").Limit(limit).Find(&rows).Error; err != nil {
			return err
		}
		for i := len(rows) - 1; i >= 0; i-- {
			var c commit.Commit
			if err := unmarshalCommit(rows[i].Data, tenant, &c); err != nil {
				return err
			}
			c.TaskSequence = rows[i].Prefix - int64(i)
			out = append(out, c)
		}
		return nil
	})
	return out, err
}

// LatestReview reads the newest verdict commit on a result commit.
func (s *Store) LatestReview(ctx context.Context, tenant, taskID, resultCommitID string) (acceptance.Review, error) {
	var c commit.Commit
	err := s.use(ctx, false, func(db *gorm.DB) error {
		var row commitRow
		if err := db.Where("task_key = ? AND ref_id = ? AND kind IN ?", key(tenant, taskID), resultCommitID, []string{acceptance.KindApproved, acceptance.KindRejected}).Order("sequence DESC").First(&row).Error; err != nil {
			return err
		}
		return unmarshalCommit(row.Data, tenant, &c)
	})
	if err != nil {
		return acceptance.Review{}, err
	}
	outcome := acceptance.OutcomeRejected
	if c.Kind == acceptance.KindApproved {
		outcome = acceptance.OutcomeApproved
	}
	return acceptance.Review{CommitID: c.RefID, Reviewer: c.Author, Outcome: outcome, Reason: c.Body}, nil
}

// unmarshalCommit restores a stored commit; its tenant is the key's, never
// part of the stored JSON.
func unmarshalCommit(data []byte, tenant string, c *commit.Commit) error {
	if err := json.Unmarshal(data, c); err != nil {
		return err
	}
	c.Tenant = tenant
	return nil
}

// RejectedResults counts distinct results across the task timeline. A
// second verdict on the same result does not constitute another revision.
func (s *Store) RejectedResults(ctx context.Context, tenant string, ids []string) (map[string]int, error) {
	counts := map[string]int{}
	err := s.use(ctx, false, func(db *gorm.DB) error {
		for start := 0; start < len(ids); start += 500 {
			keys := make([]string, 0, min(500, len(ids)-start))
			byKey := map[string]string{}
			for _, id := range ids[start:min(start+500, len(ids))] {
				k := key(tenant, id)
				keys = append(keys, k)
				byKey[k] = id
			}
			var rows []struct {
				TaskKey string
				Total   int
			}
			if err := db.Model(&commitRow{}).Select("task_key, COUNT(DISTINCT ref_id) AS total").Where("task_key IN ? AND kind = ?", keys, acceptance.KindRejected).Group("task_key").Scan(&rows).Error; err != nil {
				return err
			}
			for _, r := range rows {
				counts[byKey[r.TaskKey]] = r.Total
			}
		}
		return nil
	})
	return counts, err
}
