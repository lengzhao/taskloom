package sql

import (
	"encoding/json"
	"log/slog"

	"github.com/lengzhao/taskloom/domain/security"
	"gorm.io/gorm"
)

// Report legacy conflicts without changing IDs, versions or audit history.
func checkExistingNames(db *gorm.DB) error {
	type scope struct{ tenant, kind, owner, name string }
	seen := map[scope]string{}
	check := func(tenant, kind, owner, name, id string) {
		k := scope{tenant, kind, owner, security.NameKey(name)}
		if k.name == "" {
			return
		}
		if first, ok := seen[k]; ok {
			slog.Warn("duplicate name; rename one of these records", "tenant", tenant, "kind", kind, "first_id", first, "other_id", id)
		} else {
			seen[k] = id
		}
	}
	var people []principalRecord
	if err := db.Select("tenant", "kind", "owner_id", "name", "subject").Where("name <> ''").Find(&people).Error; err != nil {
		return err
	}
	for _, p := range people {
		check(p.Tenant, p.Kind, p.OwnerID, p.Name, p.Subject)
	}
	rows, err := db.Model(&projectRow{}).Select("tenant", "id", "data").Rows()
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var r projectRow
		if err = rows.Scan(&r.Tenant, &r.ID, &r.Data); err != nil {
			return err
		}
		var p struct{ Name string }
		if err = json.Unmarshal(r.Data, &p); err != nil {
			return err
		}
		check(r.Tenant, "project", "", p.Name, r.ID)
	}
	return rows.Err()
}
