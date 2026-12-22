package sql

import (
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestReleaseEmptyWaits(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if err = migrate(t.Context(), db, "sqlite"); err != nil {
		t.Fatal(err)
	}
	for id, data := range map[string]string{"empty": "{}", "valid": `{"Tasks":["dep"]}`, "cleared": ""} {
		k := key("tenant", id)
		for _, r := range []any{&treeTask{Key: k, Tenant: "tenant", ID: id}, &waitRow{Key: k, Version: 2, Data: []byte(data)}} {
			if err = db.Create(r).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	for range 2 {
		if err = releaseEmptyWaits(db); err != nil {
			t.Fatal(err)
		}
	}
	var events []taskEventRow
	if err = db.Find(&events).Error; err != nil || len(events) != 1 || events[0].Resource != "empty" || events[0].Operation != "wait.released" || events[0].Sequence < 1 {
		t.Fatal(err, events)
	}
	for id, v := range map[string]int64{"empty": 3, "valid": 2, "cleared": 2} {
		var r waitRow
		if err = db.Where("row_key = ?", key("tenant", id)).Take(&r).Error; err != nil || r.Version != v || (len(r.Data) > 0) != (id == "valid") {
			t.Fatal(err, id, r)
		}
	}
}

func TestWaitIndexUpgrade(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if err = migrate(t.Context(), db, "sqlite"); err != nil {
		t.Fatal(err)
	}
	if err = db.Migrator().DropIndex(&waitEdge{}, "idx_wait_tenant_source"); err != nil {
		t.Fatal(err)
	}
	if err = db.Where("id = ?", "task/006").Delete(&migrationRecord{}).Error; err != nil {
		t.Fatal(err)
	}
	edge := waitEdge{Tenant: "a", Target: "x", Source: "y"}
	if err = db.Create(&edge).Error; err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = migrate(t.Context(), db, "sqlite"); err != nil {
			t.Fatal(err)
		}
		if !db.Migrator().HasIndex(&waitEdge{}, "idx_wait_tenant_source") {
			t.Fatal("source index missing")
		}
		if err = db.Where(&edge).Take(&waitEdge{}).Error; err != nil {
			t.Fatal(err)
		}
	}
}
