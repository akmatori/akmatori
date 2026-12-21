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
	created := start.Add(time.Second)
	done := start.Add(10 * time.Minute)
	for _, inc := range []Incident{
		{UUID: "live", Status: IncidentStatusCompleted},
		{UUID: "merged", Status: IncidentStatusMerged, MergedIntoUUID: "live"},
		// CloseIncident can close a merged incident; the pointer stays.
		{UUID: "merged-closed", Status: IncidentStatusClosed, MergedIntoUUID: "live"},
	} {
		inc.SourceKind, inc.StartedAt, inc.CreatedAt, inc.CompletedAt = IncidentSourceKindAlert, start, created, &done
		if err := db.Create(&inc).Error; err != nil {
			t.Fatal(err)
		}
	}
	// The event backfill stamps every alert older than the events table, real
	// ones included, so a backfill event does not identify a false row.
	if err := db.Create(&Event{UUID: "ev-backfill", Classification: EventClassificationBackfill, ReceivedAt: start}).Error; err != nil {
		t.Fatal(err)
	}
	later := created.Add(time.Minute)
	for _, a := range []Alert{
		{UUID: "phantom", IncidentUUID: "merged", EventUUID: "ev-backfill", FiredAt: start, CreatedAt: created},
		{UUID: "phantom-no-event", IncidentUUID: "merged", FiredAt: start, CreatedAt: created},
		{UUID: "phantom-closed", IncidentUUID: "merged-closed", FiredAt: start, CreatedAt: created},
		{UUID: "real-on-merged", IncidentUUID: "merged", EventUUID: "ev-backfill", FiredAt: later, CreatedAt: later},
		{UUID: "backfilled-live", IncidentUUID: "live", FiredAt: start, CreatedAt: created},
	} {
		a.Status = AlertStatusFiring
		if err := db.Create(&a).Error; err != nil {
			t.Fatal(err)
		}
	}

	for i := 0; i < 2; i++ { // idempotent
		if err := migrateResolveMergedBackfillAlerts(db); err != nil {
			t.Fatalf("run %d: %v", i+1, err)
		}
	}

	resolved := map[string]bool{
		"phantom": true, "phantom-no-event": true, "phantom-closed": true,
		"real-on-merged": false, "backfilled-live": false,
	}
	var alerts []Alert
	db.Find(&alerts)
	if len(alerts) != len(resolved) {
		t.Fatalf("alerts = %d, want %d (nothing deleted)", len(alerts), len(resolved))
	}
	for _, a := range alerts {
		if !resolved[a.UUID] {
			if a.Status != AlertStatusFiring || a.ResolvedAt != nil {
				t.Errorf("%s was resolved, want it untouched", a.UUID)
			}
			continue
		}
		if a.Status != AlertStatusResolved || a.ResolvedBy != AlertResolvedByMigration ||
			a.ResolvedAt == nil || !a.ResolvedAt.Equal(done) {
			t.Errorf("%s = %s by %q at %v, want resolved by migration at %v", a.UUID, a.Status, a.ResolvedBy, a.ResolvedAt, done)
		}
	}
}
