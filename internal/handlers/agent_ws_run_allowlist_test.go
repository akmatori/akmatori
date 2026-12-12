package handlers

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/akmatori/akmatori/internal/database"
	"github.com/akmatori/akmatori/internal/services"
	"gorm.io/gorm"
)

// seedDispatchRuns creates run rows for runIDs in scope incident-skill.
func seedDispatchRuns(t *testing.T, runIDs ...string) {
	t.Helper()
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
	seedDispatchRuns(t, "run-1")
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
	stubFallback(handler, nil)

	if _, err := handler.StartIncident("scope-x", "run-new", "task", nil, nil, nil, IncidentCallback{}); err != nil {
		t.Fatalf("StartIncident: %v", err)
	}
	// The frame says the same as the row: [] and not null.
	_, raw := readFrame(t, conn, AgentMessageTypeNewIncident)
	if list, ok := raw["tool_allowlist"].([]any); !ok || len(list) != 0 {
		t.Errorf("frame tool_allowlist = %v, want []", raw["tool_allowlist"])
	}

	run := runRow(t, "run-new")
	if run.ScopeUUID != "scope-x" {
		t.Errorf("scope = %q, want scope-x", run.ScopeUUID)
	}
	if run.ToolAllowlist != "[]" {
		t.Errorf("tool_allowlist = %q, want [] (no tools)", run.ToolAllowlist)
	}
}

// The worker must not get the frame before the allowlist is stored: a tool
// call that arrives first would be refused.
func TestStartIncident_StoresAllowlistBeforeTheFrame(t *testing.T) {
	handler, conn, cleanup := setupOneshotTest(t)
	defer cleanup()
	seedDispatchRuns(t, "run-1")
	stubFallback(handler, nil)

	writing, release := make(chan struct{}, 1), make(chan struct{})
	first := true
	if err := database.DB.Callback().Update().Before("gorm:update").Register("test:block", func(*gorm.DB) {
		if first {
			first = false
			writing <- struct{}{}
			<-release
		}
	}); err != nil {
		t.Fatal(err)
	}

	frame := make(chan error, 1)
	go func() {
		_, _, err := conn.ReadMessage()
		frame <- err
	}()
	started := make(chan error, 1)
	go func() {
		_, err := handler.StartIncident("incident-skill", "run-1", "task", nil, nil, nil, IncidentCallback{})
		started <- err
	}()

	select {
	case <-writing:
	case <-time.After(2 * time.Second):
		t.Fatal("dispatch did not store the allowlist")
	}
	select {
	case <-frame:
		t.Error("the worker got the frame before the allowlist was stored")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err := <-started; err != nil {
		t.Fatalf("StartIncident: %v", err)
	}
	select {
	case err := <-frame:
		if err != nil {
			t.Fatalf("read worker frame: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the worker got no frame")
	}
}

func TestStartIncident_AllowlistWriteFailureStopsTheDispatch(t *testing.T) {
	handler, conn, cleanup := setupOneshotTest(t)
	defer cleanup()
	seedDispatchRuns(t, "run-1")
	stubFallback(handler, nil)
	dbErr := errors.New("db down")
	if err := database.DB.Callback().Update().Before("gorm:update").Register("test:fail", func(tx *gorm.DB) {
		_ = tx.AddError(dbErr)
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := handler.StartIncident("incident-skill", "run-1", "task", nil, nil, nil, IncidentCallback{}); !errors.Is(err, dbErr) {
		t.Fatalf("err = %v, want the database error", err)
	}
	if handler.ReleaseRun("incident-skill", "run-1") {
		t.Error("a run that was not sent must not own the callback")
	}
	// The next frame the worker reads is the marker: the run was not sent.
	handler.mu.Lock()
	err := handler.workerConn.WriteJSON(map[string]string{"type": "marker"})
	handler.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if err := conn.ReadJSON(&got); err != nil || got["type"] != "marker" {
		t.Fatalf("first frame = %v (err %v), want the marker", got, err)
	}
}

func TestStartIncident_NoWorkerLeavesNoRunRow(t *testing.T) {
	handler, _, cleanup := setupOneshotTest(t)
	defer cleanup()
	stubFallback(handler, nil)
	handler.mu.Lock()
	conn := handler.workerConn
	handler.workerConn = nil
	handler.mu.Unlock()
	defer func() {
		handler.mu.Lock()
		handler.workerConn = conn
		handler.mu.Unlock()
	}()

	if _, err := handler.StartIncident("scope-x", "", "task", nil, nil, nil, IncidentCallback{}); !errors.Is(err, ErrWorkerNotConnected) {
		t.Fatalf("err = %v, want ErrWorkerNotConnected", err)
	}
	var n int64
	if err := database.DB.Model(&database.AgentRun{}).Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("run rows = %d (err %v), want 0", n, err)
	}
}
