package handlers

import (
	"encoding/json"
	"testing"

	"github.com/akmatori/akmatori/internal/database"
	"github.com/akmatori/akmatori/internal/services"
)

// migrateRuns adds the run tables to the test DB that setupOneshotTest opened
// and seeds rows for runIDs in scope incident-skill.
func migrateRuns(t *testing.T, runIDs ...string) {
	t.Helper()
	if err := database.DB.AutoMigrate(&database.Incident{}, &database.AgentRun{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	for _, id := range runIDs {
		if err := database.DB.Create(&database.AgentRun{RunID: id, ScopeUUID: "incident-skill"}).Error; err != nil {
			t.Fatalf("seed run: %v", err)
		}
	}
}

func runRow(t *testing.T, runID string) database.AgentRun {
	t.Helper()
	var run database.AgentRun
	if err := database.DB.Where("run_id = ?", runID).First(&run).Error; err != nil {
		t.Fatalf("read run %s: %v", runID, err)
	}
	return run
}

// The gateway authorizes a run's tool calls against the allowlist on its
// row, so dispatch must store it, on an existing row or a new one.
func TestStartIncident_StoresRunAllowlist(t *testing.T) {
	handler, conn, cleanup := setupOneshotTest(t)
	defer cleanup()
	migrateRuns(t, "run-1")
	stubFallback(handler, nil)

	allowlist := []services.ToolAllowlistEntry{{InstanceID: 3, LogicalName: "prod-ssh", ToolType: "ssh"}, {ToolType: "memory"}}
	if _, err := handler.StartIncident("incident-skill", "run-1", "task", nil, nil, allowlist, IncidentCallback{}); err != nil {
		t.Fatalf("StartIncident: %v", err)
	}
	readFrame(t, conn, AgentMessageTypeNewIncident)

	var got []services.ToolAllowlistEntry
	if err := json.Unmarshal([]byte(runRow(t, "run-1").ToolAllowlist), &got); err != nil {
		t.Fatalf("stored allowlist is not JSON: %v", err)
	}
	if len(got) != 2 || got[0] != allowlist[0] || got[1] != allowlist[1] {
		t.Fatalf("stored allowlist = %+v, want %+v", got, allowlist)
	}
}

func TestStartIncident_NilAllowlistStoredAsEmptyOnNewRow(t *testing.T) {
	handler, conn, cleanup := setupOneshotTest(t)
	defer cleanup()
	migrateRuns(t)
	stubFallback(handler, nil)

	if _, err := handler.StartIncident("scope-x", "run-new", "task", nil, nil, nil, IncidentCallback{}); err != nil {
		t.Fatalf("StartIncident: %v", err)
	}
	readFrame(t, conn, AgentMessageTypeNewIncident)

	run := runRow(t, "run-new")
	if run.ScopeUUID != "scope-x" {
		t.Errorf("scope = %q, want scope-x", run.ScopeUUID)
	}
	if run.ToolAllowlist != "[]" {
		t.Errorf("tool_allowlist = %q, want [] (no tools)", run.ToolAllowlist)
	}
}
