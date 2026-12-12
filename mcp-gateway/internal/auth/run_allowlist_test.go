package auth

import (
	"context"
	"testing"
	"time"

	"github.com/akmatori/mcp-gateway/internal/database"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func newRunDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&database.AgentRun{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

func addRun(t *testing.T, db *gorm.DB, runID, scope, status, allowlist string) {
	t.Helper()
	if err := db.Create(&database.AgentRun{RunID: runID, ScopeUUID: scope, Status: status, ToolAllowlist: allowlist}).Error; err != nil {
		t.Fatalf("create run: %v", err)
	}
}

const sshAllowlist = `[{"instance_id":1,"logical_name":"prod-ssh","tool_type":"ssh"}]`

func TestRunAllowlist_RunningRunOfScope(t *testing.T) {
	db := newRunDB(t)
	addRun(t, db, "run-1", "scope-1", "running", sshAllowlist)
	r := NewRunAllowlists(db, time.Minute)

	got := r.RunAllowlist(context.Background(), "run-1", "scope-1")
	if len(got) != 1 || got[0].ToolType != "ssh" || got[0].LogicalName != "prod-ssh" {
		t.Fatalf("got %+v, want the stored ssh entry", got)
	}
}

func TestRunAllowlist_FailsClosed(t *testing.T) {
	db := newRunDB(t)
	addRun(t, db, "run-ok", "scope-1", "running", sshAllowlist)
	addRun(t, db, "run-done", "scope-1", "completed", sshAllowlist)
	addRun(t, db, "run-failed", "scope-1", "failed", sshAllowlist)
	addRun(t, db, "run-superseded", "scope-1", "superseded", sshAllowlist)
	addRun(t, db, "run-none", "scope-1", "running", "")
	addRun(t, db, "run-null", "scope-1", "running", "null")
	addRun(t, db, "run-bad", "scope-1", "running", "{not json")

	cases := []struct{ name, runID, scope string }{
		{"no run id", "", "scope-1"},
		{"no scope", "run-ok", ""},
		{"unknown run", "run-missing", "scope-1"},
		{"other scope", "run-ok", "scope-2"},
		{"completed run", "run-done", "scope-1"},
		{"failed run", "run-failed", "scope-1"},
		{"superseded run", "run-superseded", "scope-1"},
		{"no stored allowlist", "run-none", "scope-1"},
		{"null allowlist", "run-null", "scope-1"},
		{"malformed allowlist", "run-bad", "scope-1"},
	}
	r := NewRunAllowlists(db, time.Minute)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := r.RunAllowlist(context.Background(), tc.runID, tc.scope)
			if got == nil || len(got) != 0 {
				t.Fatalf("got %+v, want a non-nil empty allowlist (reject all)", got)
			}
		})
	}
}

func TestRunAllowlist_NilResolverAndDB(t *testing.T) {
	var r *RunAllowlists
	if got := r.RunAllowlist(context.Background(), "run-1", "scope-1"); got == nil || len(got) != 0 {
		t.Fatalf("nil resolver: got %+v, want empty", got)
	}
	r = NewRunAllowlists(nil, time.Minute)
	if got := r.RunAllowlist(context.Background(), "run-1", "scope-1"); got == nil || len(got) != 0 {
		t.Fatalf("nil db: got %+v, want empty", got)
	}
}

func TestRunAllowlist_CacheKeepsScopeCheckAndExpires(t *testing.T) {
	db := newRunDB(t)
	addRun(t, db, "run-1", "scope-1", "running", sshAllowlist)
	r := NewRunAllowlists(db, 10*time.Second)
	now := time.Unix(1000, 0)
	r.now = func() time.Time { return now }

	if got := r.RunAllowlist(context.Background(), "run-1", "scope-1"); len(got) != 1 {
		t.Fatalf("first lookup: got %+v", got)
	}
	// A cached run still refuses another scope.
	if got := r.RunAllowlist(context.Background(), "run-1", "scope-2"); len(got) != 0 {
		t.Fatalf("cached run, other scope: got %+v, want empty", got)
	}
	// The run finishes; the cache answers until the TTL ends, then the row does.
	if err := db.Model(&database.AgentRun{}).Where("run_id = ?", "run-1").Update("status", "completed").Error; err != nil {
		t.Fatal(err)
	}
	if got := r.RunAllowlist(context.Background(), "run-1", "scope-1"); len(got) != 1 {
		t.Fatalf("within TTL: got %+v, want the cached entry", got)
	}
	now = now.Add(11 * time.Second)
	if got := r.RunAllowlist(context.Background(), "run-1", "scope-1"); len(got) != 0 {
		t.Fatalf("after TTL, finished run: got %+v, want empty", got)
	}
}

func TestRunAllowlist_ReturnsACopy(t *testing.T) {
	db := newRunDB(t)
	addRun(t, db, "run-1", "scope-1", "running", sshAllowlist)
	r := NewRunAllowlists(db, time.Minute)

	got := r.RunAllowlist(context.Background(), "run-1", "scope-1")
	got[0].ToolType = "zabbix"
	if again := r.RunAllowlist(context.Background(), "run-1", "scope-1"); again[0].ToolType != "ssh" {
		t.Fatalf("cache was mutated through a returned slice: %+v", again)
	}
}
