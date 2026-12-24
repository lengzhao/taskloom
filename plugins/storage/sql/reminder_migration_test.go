package sql

import (
	"math"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestRecheckActorRemindersOnUpgrade(t *testing.T) {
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
	if err = db.Where("id = ?", "notify/007").Delete(&migrationRecord{}).Error; err != nil {
		t.Fatal(err)
	}
	rows := []reminderRow{
		{Key: "parked", ActivityMS: 123, NextMS: math.MaxInt64, AgentMinutes: 60, AgentSeq: 22},
		{Key: "scheduled", ActivityMS: 456, NextMS: 789},
		{Key: "done", ActivityMS: 123, NextMS: math.MaxInt64},
	}
	for _, r := range rows {
		status := "active"
		if r.Key == "done" {
			status = "completed"
		}
		if err = db.Create(&positionRow{Key: r.Key, Data: []byte(`{"Status":"` + status + `"}`)}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err = db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	rows[0].NextMS = 0
	for i := range 2 {
		if err = migrate(t.Context(), db, "sqlite"); err != nil {
			t.Fatal(err)
		}
		for _, want := range rows {
			var got reminderRow
			if err = db.Where("row_key = ?", want.Key).Take(&got).Error; err != nil || got != want {
				t.Fatalf("open %d: got %+v want %+v: %v", i, got, want, err)
			}
		}
		// After the first scan, restarting must leave parked clocks alone.
		rows[0].NextMS = math.MaxInt64
		if err = db.Save(&rows[0]).Error; err != nil {
			t.Fatal(err)
		}
	}
}
