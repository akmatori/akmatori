package services

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/akmatori/akmatori/internal/database"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestParseMemoryUsed(t *testing.T) {
	cases := map[string]struct {
		text string
		want []string
	}{
		"inline":       {"Findings...\n\nMemory used: [[global/edge-nic]], [[linux-admin/disk-full]]", []string{"global/edge-nic", "linux-admin/disk-full"}},
		"list below":   {"**Memory used:**\n- [[edge-nic]]\n- [[global/disk-full]]\n\nNot this: [[other]]", []string{"edge-nic", "global/disk-full"}},
		"none":         {"Memory used: none", nil},
		"no block":     {"We used [[edge-nic]] above", nil},
		"dedupe":       {"Memory used: [[a]] [[a]]\n[[a]] [[b]]", []string{"a", "b"}},
		"stops at gap": {"Memory used:\n[[a]]\n\n[[b]]", []string{"a"}},
	}
	for name, c := range cases {
		got := ParseMemoryUsed(c.text)
		if strings.Join(got, ",") != strings.Join(c.want, ",") {
			t.Errorf("%s: got %v, want %v", name, got, c.want)
		}
	}
}

func usageTestDB(t *testing.T) (*gorm.DB, *MemoryService) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open("file:"+strings.ReplaceAll(t.Name(), "/", "_")+"?mode=memory&cache=shared&_busy_timeout=5000"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&database.Memory{}, &database.MemoryUse{}, &database.Incident{}, &database.GeneralSettings{}); err != nil {
		t.Fatal(err)
	}
	orig := database.DB
	database.DB = db
	t.Cleanup(func() { database.DB = orig })
	return db, &MemoryService{db: db, memoryDir: t.TempDir()}
}

// TestRecordCitedMemories: cited refs become use rows and counters, unknown
// names are ignored, a bare name resolves to global first.
func TestRecordCitedMemories(t *testing.T) {
	db, mem := usageTestDB(t)
	db.Create(&database.Memory{Scope: "global", Name: "edge-nic", Type: "fact", Description: "d", Body: "b"})
	db.Create(&database.Memory{Scope: "linux-admin", Name: "edge-nic", Type: "fact", Description: "d", Body: "b"})
	db.Create(&database.Memory{Scope: "redis", Name: "port", Type: "fact", Description: "d", Body: "b"})

	n := mem.RecordCitedMemories("run-1", "inc-1", "Report.\n\nMemory used: [[edge-nic]], [[redis/port]], [[nope]], [[bad name]]")
	if n != 2 {
		t.Fatalf("recorded %d, want 2", n)
	}
	var uses []database.MemoryUse
	db.Order("memory_id").Find(&uses)
	if len(uses) != 2 || uses[0].Kind != database.MemoryUseCited || uses[0].RunID != "run-1" || uses[0].IncidentUUID != "inc-1" {
		t.Fatalf("uses: %+v", uses)
	}
	var global, skill database.Memory
	db.Where("scope = ? AND name = ?", "global", "edge-nic").Take(&global)
	if global.UseCount != 1 || global.LastUsedAt == nil {
		t.Errorf("global/edge-nic: count %d last %v", global.UseCount, global.LastUsedAt)
	}
	db.Where("scope = ? AND name = ?", "linux-admin", "edge-nic").Take(&skill)
	if skill.UseCount != 0 {
		t.Errorf("bare name resolved to the skill scope: %+v", skill)
	}
	if mem.RecordCitedMemories("run-2", "", "Memory used: none") != 0 {
		t.Error("none recorded something")
	}

	// A search hit moves last_used_at only.
	var port database.Memory
	db.Where("scope = ? AND name = ?", "redis", "port").Take(&port)
	before := port.UseCount
	if err := RecordMemoryUses(db, []uint{port.ID}, "run-3", "", database.MemoryUseSearch, time.Now()); err != nil {
		t.Fatal(err)
	}
	var after database.Memory
	db.Where("id = ?", port.ID).Take(&after)
	if after.UseCount != before || after.LastUsedAt == nil {
		t.Errorf("search hit changed use_count: %+v", after)
	}

	// The memories an incident's runs used, newest use first.
	used, err := mem.ListMemories(MemoryFilter{UsedInIncident: "inc-1"})
	if err != nil || len(used) != 2 {
		t.Fatalf("used in inc-1: %d %v", len(used), err)
	}
	if used, _ := mem.ListMemories(MemoryFilter{UsedInIncident: "inc-1", Scope: "redis"}); len(used) != 1 || used[0].Name != "port" {
		t.Errorf("scope filter: %+v", used)
	}

	// Deleting the memory removes its uses.
	if err := mem.DeleteMemory(port.ID); err != nil {
		t.Fatal(err)
	}
	var left int64
	db.Model(&database.MemoryUse{}).Where("memory_id = ?", port.ID).Count(&left)
	if left != 0 {
		t.Errorf("uses left after delete: %d", left)
	}
}

// TestMemoryIncidentCount: distinct incidents that read or cited the memory;
// search hits and request runs do not count, a merged incident counts as its
// survivor, a deleted incident still counts, and the grade does not move.
func TestMemoryIncidentCount(t *testing.T) {
	db, mem := usageTestDB(t)
	used := database.Memory{Scope: "global", Name: "gap", Type: "fact", Description: "d", Body: "b", Evidence: MemoryEvidenceUnverified, Claim: MemoryClaimCausal}
	searched := database.Memory{Scope: "global", Name: "port", Type: "fact", Description: "d", Body: "b"}
	db.Create(&used)
	db.Create(&searched)
	for _, inc := range []database.Incident{
		{UUID: "inc-1", Status: database.IncidentStatusClosed},
		{UUID: "inc-2", Status: database.IncidentStatusClosed},
		{UUID: "inc-child", Status: database.IncidentStatusMerged, MergedIntoUUID: "inc-1"},
	} {
		if err := db.Create(&inc).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, u := range []struct{ run, incident, kind string }{
		{"run-1", "inc-1", database.MemoryUseGet},
		{"run-1", "inc-1", database.MemoryUseCited},
		{"run-2", "inc-1", database.MemoryUseGet},
		{"run-3", "inc-child", database.MemoryUseGet},
		{"run-4", "inc-2", database.MemoryUseCited},
		{"run-5", "inc-deleted", database.MemoryUseGet},
		{"run-6", "inc-search", database.MemoryUseSearch},
		{"run-7", "", database.MemoryUseGet},
	} {
		if err := RecordMemoryUses(db, []uint{used.ID}, u.run, u.incident, u.kind, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if err := RecordMemoryUses(db, []uint{searched.ID}, "run-1", "inc-1", database.MemoryUseSearch, time.Now()); err != nil {
		t.Fatal(err)
	}

	got, err := mem.GetMemory(used.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.IncidentCount != 3 {
		t.Errorf("get: incident count %d, want 3", got.IncidentCount)
	}
	if got.Evidence != MemoryEvidenceUnverified {
		t.Errorf("repeated use changed the grade to %q", got.Evidence)
	}
	want := map[string]int{"gap": 3, "port": 0}
	for _, f := range []MemoryFilter{{}, {UsedInIncident: "inc-1"}} {
		list, err := mem.ListMemories(f)
		if err != nil || len(list) != 2 {
			t.Fatalf("list %+v: %d %v", f, len(list), err)
		}
		for _, m := range list {
			if m.IncidentCount != want[m.Name] {
				t.Errorf("list %+v: %s incident count %d, want %d", f, m.Name, m.IncidentCount, want[m.Name])
			}
		}
	}
}

// incidentCounts returns the memory's incident count from the detail and the
// list read.
func incidentCounts(t *testing.T, mem *MemoryService, id uint) [2]int {
	t.Helper()
	got, err := mem.GetMemory(id)
	if err != nil {
		t.Fatal(err)
	}
	list, err := mem.ListMemories(MemoryFilter{})
	if err != nil || len(list) != 1 {
		t.Fatalf("list: %d %v", len(list), err)
	}
	return [2]int{got.IncidentCount, list[0].IncidentCount}
}

// TestMemoryIncidentCount_MergeChain: A merged into B, B merged into C later:
// one incident, before and after retention deletes the merged rows, in
// whatever order they expire.
func TestMemoryIncidentCount_MergeChain(t *testing.T) {
	for name, order := range map[string][]string{
		"child first":  {"inc-a", "inc-b"},
		"middle first": {"inc-b", "inc-a"},
		"one pass":     {"inc-b,inc-a"},
	} {
		t.Run(name, func(t *testing.T) {
			db, mem := usageTestDB(t)
			if err := db.AutoMigrate(&database.AgentRun{}, &database.Alert{}, &database.Event{}, &database.RetentionSettings{}); err != nil {
				t.Fatal(err)
			}
			db.Create(&database.RetentionSettings{Enabled: true, RetentionDays: 30, CleanupIntervalHours: 6})
			m := database.Memory{Scope: "global", Name: "gap", Type: "fact", Description: "d", Body: "b"}
			db.Create(&m)
			recent, old := time.Now(), time.Now().AddDate(0, 0, -60)
			for _, inc := range []database.Incident{
				{UUID: "inc-c", Status: database.IncidentStatusClosed, ResolvedAt: &recent},
				{UUID: "inc-b", Status: database.IncidentStatusMerged, MergedIntoUUID: "inc-c", ResolvedAt: &recent},
				{UUID: "inc-a", Status: database.IncidentStatusMerged, MergedIntoUUID: "inc-b", ResolvedAt: &recent},
			} {
				if err := db.Create(&inc).Error; err != nil {
					t.Fatal(err)
				}
				if err := RecordMemoryUses(db, []uint{m.ID}, "run-"+inc.UUID, inc.UUID, database.MemoryUseGet, recent); err != nil {
					t.Fatal(err)
				}
			}
			if got := incidentCounts(t, mem, m.ID); got != [2]int{1, 1} {
				t.Fatalf("merge chain: get, list count %v, want 1, 1", got)
			}
			for _, step := range order {
				expired := strings.Split(step, ",")
				db.Model(&database.Incident{}).Where("uuid IN ?", expired).UpdateColumn("resolved_at", old)
				res, err := NewRetentionService(t.TempDir(), db).RunCleanup()
				if err != nil || len(res.Errors) > 0 || res.ExpiredIncidentsDeleted != len(expired) {
					t.Fatalf("cleanup %s: %+v %v", step, res, err)
				}
				if got := incidentCounts(t, mem, m.ID); got != [2]int{1, 1} {
					t.Errorf("after deleting %s: get, list count %v, want 1, 1", step, got)
				}
			}
		})
	}
}

// TestRetention_KeepsUsedInIncident: deleting merged incidents keeps the
// incident count and does not list their memories, read or only found by
// search, as used by the survivor's runs.
func TestRetention_KeepsUsedInIncident(t *testing.T) {
	db, mem := usageTestDB(t)
	if err := db.AutoMigrate(&database.AgentRun{}, &database.Alert{}, &database.Event{}, &database.RetentionSettings{}); err != nil {
		t.Fatal(err)
	}
	db.Create(&database.RetentionSettings{Enabled: true, RetentionDays: 30, CleanupIntervalHours: 6})
	recent, old := time.Now(), time.Now().AddDate(0, 0, -60)
	for _, inc := range []database.Incident{
		{UUID: "inc-c", Status: database.IncidentStatusClosed, ResolvedAt: &recent},
		{UUID: "inc-b", Status: database.IncidentStatusMerged, MergedIntoUUID: "inc-c", ResolvedAt: &old},
		{UUID: "inc-a", Status: database.IncidentStatusMerged, MergedIntoUUID: "inc-b", ResolvedAt: &old},
	} {
		if err := db.Create(&inc).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, u := range []struct{ name, incident, kind string }{
		{"shared", "inc-a", database.MemoryUseGet},
		{"shared", "inc-c", database.MemoryUseGet},
		{"child-read", "inc-a", database.MemoryUseGet},
		{"child-read", "inc-b", database.MemoryUseCited},
		{"child-search", "inc-a", database.MemoryUseSearch},
	} {
		m := database.Memory{Scope: "global", Name: u.name, Type: "fact", Description: "d", Body: "b"}
		if err := db.Where("name = ?", u.name).FirstOrCreate(&m).Error; err != nil {
			t.Fatal(err)
		}
		if err := RecordMemoryUses(db, []uint{m.ID}, "run-"+u.incident, u.incident, u.kind, recent); err != nil {
			t.Fatal(err)
		}
	}
	// As the gateway inserts: its model has no survivor_uuid column.
	db.Exec("UPDATE memory_uses SET survivor_uuid = NULL")

	check := func(when string) {
		t.Helper()
		for incident, want := range map[string]string{
			"":      "child-read=1 child-search=0 shared=1",
			"inc-a": "child-read=1 child-search=0 shared=1",
			"inc-b": "child-read=1",
			"inc-c": "shared=1",
		} {
			list, err := mem.ListMemories(MemoryFilter{UsedInIncident: incident})
			if err != nil {
				t.Fatal(err)
			}
			got := make([]string, 0, len(list))
			for _, m := range list {
				got = append(got, fmt.Sprintf("%s=%d", m.Name, m.IncidentCount))
			}
			sort.Strings(got)
			if s := strings.Join(got, " "); s != want {
				t.Errorf("%s: used in %q: %q, want %q", when, incident, s, want)
			}
		}
	}
	check("before retention")
	res, err := NewRetentionService(t.TempDir(), db).RunCleanup()
	if err != nil || len(res.Errors) > 0 || res.ExpiredIncidentsDeleted != 2 {
		t.Fatalf("cleanup: %+v %v", res, err)
	}
	check("after retention")
}

// TestMemoryIncidentCount_OneSnapshot: a use recorded right after the
// memories are read does not show in one counter only.
func TestMemoryIncidentCount_OneSnapshot(t *testing.T) {
	reads := map[string]func(*MemoryService, uint) (*database.Memory, error){
		"get": func(s *MemoryService, id uint) (*database.Memory, error) { return s.GetMemory(id) },
		"list": func(s *MemoryService, _ uint) (*database.Memory, error) {
			list, err := s.ListMemories(MemoryFilter{})
			if err != nil || len(list) != 1 {
				return nil, fmt.Errorf("list: %d memories, err %v", len(list), err)
			}
			return &list[0], nil
		},
	}
	for name, read := range reads {
		t.Run(name, func(t *testing.T) {
			db, mem := usageTestDB(t)
			m := database.Memory{Scope: "global", Name: "gap", Type: "fact", Description: "d", Body: "b"}
			db.Create(&m)
			if err := RecordMemoryUses(db, []uint{m.ID}, "run-1", "inc-1", database.MemoryUseGet, time.Now()); err != nil {
				t.Fatal(err)
			}
			recorded := false
			if err := db.Callback().Query().After("gorm:after_query").Register("test:concurrent_use", func(*gorm.DB) {
				if recorded {
					return
				}
				recorded = true
				if err := RecordMemoryUses(db, []uint{m.ID}, "run-2", "inc-2", database.MemoryUseGet, time.Now()); err != nil {
					t.Error(err)
				}
			}); err != nil {
				t.Fatal(err)
			}
			got, err := read(mem, m.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !recorded || got.UseCount != 1 || got.IncidentCount != 1 {
				t.Errorf("recorded %v: used %d times in %d incidents, want 1 in 1", recorded, got.UseCount, got.IncidentCount)
			}
		})
	}
}

// TestManifestRank_UsedMemoryStaysInCap: within the cap, a memory used
// recently outranks a newer unused one, and a brand-new memory is visible.
func TestManifestRank_UsedMemoryStaysInCap(t *testing.T) {
	now := time.Now()
	old := now.Add(-30 * 24 * time.Hour)
	used := now.Add(-time.Hour)
	entries := []database.Memory{
		{Name: "old-used", Type: "fact", UpdatedAt: old, LastUsedAt: &used},
		{Name: "mid-unused", Type: "fact", UpdatedAt: now.Add(-10 * 24 * time.Hour)},
		{Name: "brand-new", Type: "fact", UpdatedAt: now},
	}
	limited, truncated := limitManifestEntries(entries, 2)
	if truncated != 1 || len(limited) != 2 {
		t.Fatalf("limited %d truncated %d", len(limited), truncated)
	}
	if limited[0].Name != "brand-new" || limited[1].Name != "old-used" {
		t.Errorf("order: %s, %s", limited[0].Name, limited[1].Name)
	}
}

// TestFinishRun_RecordsCitedMemories: the final answer's block is recorded
// on the run's incident.
func TestFinishRun_RecordsCitedMemories(t *testing.T) {
	db := setupIncidentTestDB(t)
	if err := db.AutoMigrate(&database.Memory{}, &database.MemoryUse{}); err != nil {
		t.Fatal(err)
	}
	svc := newIncidentTestService(t, db)
	mem := &MemoryService{db: db, memoryDir: t.TempDir()}
	svc.SetMemoryCiter(mem)
	db.Create(&database.Memory{Scope: "global", Name: "edge-nic", Type: "fact", Description: "d", Body: "b"})
	incidentUUID := spawnAlertIncident(t, svc)
	runID, err := svc.BeginRun(RunStart{IncidentUUID: incidentUUID, RootSkill: "incident-manager"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.FinishRun(runID, RunOutcome{Response: "Root cause: NIC.\n\nMemory used: [[global/edge-nic]]"}); err != nil {
		t.Fatal(err)
	}
	var use database.MemoryUse
	if err := db.Where("run_id = ?", runID).Take(&use).Error; err != nil {
		t.Fatalf("no cited use: %v", err)
	}
	if use.IncidentUUID != incidentUUID || use.Kind != database.MemoryUseCited {
		t.Errorf("use: %+v", use)
	}
	_ = context.Background()
}
