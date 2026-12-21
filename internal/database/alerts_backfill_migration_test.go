package database

import (
	"testing"
	"time"
)

// A merge moves the merged incident's alerts to the survivor, so a merged
// incident has no alert rows. The backfill must not read that as "predates the
// alerts table" and give it a new firing alert on every start.
func TestMigrateBackfillAlerts_SkipsMergedIncidents(t *testing.T) {
	db := setupEventsBackfillDB(t)
	if err := db.AutoMigrate(&GeneralSettings{}); err != nil {
		t.Fatal(err)
	}
	prev := DB
	DB = db
	t.Cleanup(func() { DB = prev })
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for _, inc := range []Incident{
		{UUID: "legacy", SourceKind: IncidentSourceKindAlert, Status: IncidentStatusRunning, StartedAt: start},
		{UUID: "merged", SourceKind: IncidentSourceKindAlert, Status: IncidentStatusMerged, MergedIntoUUID: "legacy", StartedAt: start},
	} {
		if err := db.Create(&inc).Error; err != nil {
			t.Fatal(err)
		}
	}

	if err := migrateBackfillAlerts(db); err != nil {
		t.Fatalf("backfill: %v", err)
	}

	var alerts []Alert
	db.Find(&alerts)
	if len(alerts) != 1 || alerts[0].IncidentUUID != "legacy" {
		t.Fatalf("alerts = %+v, want one row, on the legacy incident", alerts)
	}
}

func TestMigrateResolveMergedBackfillAlerts(t *testing.T) {
	db := setupEventsBackfillDB(t)
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	done := start.Add(10 * time.Minute)
	for _, inc := range []Incident{
		{UUID: "live", SourceKind: IncidentSourceKindAlert, Status: IncidentStatusCompleted, StartedAt: start, CompletedAt: &done},
		{UUID: "merged", SourceKind: IncidentSourceKindAlert, Status: IncidentStatusMerged, MergedIntoUUID: "live", StartedAt: start, CompletedAt: &done},
	} {
		if err := db.Create(&inc).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, e := range []Event{
		{UUID: "ev-backfill", Classification: EventClassificationBackfill, ReceivedAt: start},
		{UUID: "ev-backfill-live", Classification: EventClassificationBackfill, ReceivedAt: start},
		{UUID: "ev-real", Classification: EventClassificationLLM, ReceivedAt: start},
	} {
		if err := db.Create(&e).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, a := range []Alert{
		{UUID: "phantom", IncidentUUID: "merged", EventUUID: "ev-backfill", Status: AlertStatusFiring, FiredAt: start},
		{UUID: "real-on-merged", IncidentUUID: "merged", EventUUID: "ev-real", Status: AlertStatusFiring, FiredAt: start},
		{UUID: "backfilled-live", IncidentUUID: "live", EventUUID: "ev-backfill-live", Status: AlertStatusFiring, FiredAt: start},
	} {
		if err := db.Create(&a).Error; err != nil {
			t.Fatal(err)
		}
	}

	for i := 0; i < 2; i++ { // idempotent
		if err := migrateResolveMergedBackfillAlerts(db); err != nil {
			t.Fatalf("run %d: %v", i+1, err)
		}
	}

	want := map[string]AlertStatus{
		"phantom":         AlertStatusResolved,
		"real-on-merged":  AlertStatusFiring,
		"backfilled-live": AlertStatusFiring,
	}
	var alerts []Alert
	db.Find(&alerts)
	if len(alerts) != len(want) {
		t.Fatalf("alerts = %d, want %d (nothing deleted)", len(alerts), len(want))
	}
	for _, a := range alerts {
		if a.Status != want[a.UUID] {
			t.Errorf("%s status = %s, want %s", a.UUID, a.Status, want[a.UUID])
		}
		if a.UUID == "phantom" && (a.ResolvedAt == nil || !a.ResolvedAt.Equal(done)) {
			t.Errorf("phantom resolved_at = %v, want %v", a.ResolvedAt, done)
		}
	}
}
