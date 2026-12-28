package database

import (
	"testing"

	"github.com/google/uuid"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func setupAgentRunsDB(t *testing.T) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open in-memory sqlite: %v", err)
	}
	if err := db.AutoMigrate(&Incident{}, &AgentRun{}); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	prev := DB
	DB = db
	t.Cleanup(func() { DB = prev })
}

func mustGetRun(t *testing.T, runID string) AgentRun {
	t.Helper()
	var run AgentRun
	if err := DB.Where("run_id = ?", runID).First(&run).Error; err != nil {
		t.Fatalf("fetch run %s: %v", runID, err)
	}
	return run
}

func TestAgentRunLifecycle_Completed(t *testing.T) {
	setupAgentRunsDB(t)

	incidentUUID := uuid.NewString()
	if err := DB.Create(&Incident{
		UUID:       incidentUUID,
		Source:     "zabbix",
		SourceKind: IncidentSourceKindAlert,
	}).Error; err != nil {
		t.Fatalf("create incident: %v", err)
	}

	runID := uuid.NewString()
	if err := RecordAgentRunDispatch(runID, incidentUUID, "anthropic", "claude-sonnet-5", "high"); err != nil {
		t.Fatalf("RecordAgentRunDispatch: %v", err)
	}

	run := mustGetRun(t, runID)
	if run.Status != AgentRunStatusRunning {
		t.Fatalf("status = %s, want running", run.Status)
	}
	if run.SourceKind != IncidentSourceKindAlert {
		t.Fatalf("source_kind = %q, want %q (denormalized from incident)", run.SourceKind, IncidentSourceKindAlert)
	}

	metrics := AgentRunMetrics{
		TokensUsed:       1200,
		InputTokens:      900,
		OutputTokens:     300,
		CacheReadTokens:  500,
		CacheWriteTokens: 100,
		CostUSD:          0.042,
		ExecutionTimeMs:  61_000,
	}
	if err := CompleteAgentRun(runID, metrics, AgentRunOutcomeResolved); err != nil {
		t.Fatalf("CompleteAgentRun: %v", err)
	}

	// The frame records numbers only: the run ends when its waiter stores
	// the answer, so no reader sees a finished run with no answer.
	run = mustGetRun(t, runID)
	if run.Status != AgentRunStatusRunning {
		t.Fatalf("status = %s, want running until the answer is stored", run.Status)
	}
	if run.Outcome != AgentRunOutcomeResolved {
		t.Fatalf("outcome = %q, want resolved", run.Outcome)
	}
	if run.TokensUsed != 1200 || run.InputTokens != 900 || run.OutputTokens != 300 ||
		run.CacheReadTokens != 500 || run.CacheWriteTokens != 100 {
		t.Fatalf("token fields not persisted: %+v", run)
	}
	if run.CostUSD != 0.042 {
		t.Fatalf("cost_usd = %v, want 0.042", run.CostUSD)
	}
	if run.CompletedAt == nil {
		t.Fatal("completed_at not set")
	}

	if err := FinishAgentRun(DB, runID, AgentRunResult{Response: "root cause"}); err != nil {
		t.Fatalf("FinishAgentRun: %v", err)
	}
	if run = mustGetRun(t, runID); run.Status != AgentRunStatusCompleted || run.Response != "root cause" {
		t.Fatalf("after FinishAgentRun = %+v, want completed with the answer", run)
	}
}

func TestAgentRunLifecycle_Failed(t *testing.T) {
	setupAgentRunsDB(t)

	runID := uuid.NewString()
	if err := RecordAgentRunDispatch(runID, uuid.NewString(), "openai", "gpt-5.6", "medium"); err != nil {
		t.Fatalf("RecordAgentRunDispatch: %v", err)
	}
	if err := FailAgentRun(runID, "quota exceeded"); err != nil {
		t.Fatalf("FailAgentRun: %v", err)
	}

	run := mustGetRun(t, runID)
	if run.Status != AgentRunStatusRunning || run.ErrorMessage != "quota exceeded" {
		t.Fatalf("after the frame = {status %s, error %q}, want running with the error recorded", run.Status, run.ErrorMessage)
	}
	if err := FinishAgentRun(DB, runID, AgentRunResult{Failed: true, Response: "Error: quota exceeded"}); err != nil {
		t.Fatalf("FinishAgentRun: %v", err)
	}
	if run = mustGetRun(t, runID); run.Status != AgentRunStatusFailed {
		t.Fatalf("status = %s, want failed", run.Status)
	}
}

// A superseded run keeps its label when its late completion frame arrives,
// but still records the tokens it spent.
func TestAgentRunLifecycle_SupersededKeepsLabelRecordsMetrics(t *testing.T) {
	setupAgentRunsDB(t)

	runID := uuid.NewString()
	if err := RecordAgentRunDispatch(runID, uuid.NewString(), "google", "gemini-4", "off"); err != nil {
		t.Fatalf("RecordAgentRunDispatch: %v", err)
	}
	if err := SupersedeAgentRun(runID); err != nil {
		t.Fatalf("SupersedeAgentRun: %v", err)
	}
	if err := CompleteAgentRun(runID, AgentRunMetrics{TokensUsed: 700, CostUSD: 0.01}, ""); err != nil {
		t.Fatalf("CompleteAgentRun: %v", err)
	}

	run := mustGetRun(t, runID)
	if run.Status != AgentRunStatusSuperseded {
		t.Fatalf("status = %s, want superseded (late completion must not relabel)", run.Status)
	}
	if run.TokensUsed != 700 || run.CostUSD != 0.01 {
		t.Fatalf("late metrics not recorded: %+v", run)
	}
}

// SupersedeAgentRun must not relabel a run that already reached a terminal
// state — only a still-running run can be displaced.
func TestSupersedeAgentRun_TerminalRunUntouched(t *testing.T) {
	setupAgentRunsDB(t)

	runID := uuid.NewString()
	if err := RecordAgentRunDispatch(runID, uuid.NewString(), "anthropic", "claude-haiku-4-5", "low"); err != nil {
		t.Fatalf("RecordAgentRunDispatch: %v", err)
	}
	if err := FinishAgentRun(DB, runID, AgentRunResult{Response: "done"}); err != nil {
		t.Fatalf("FinishAgentRun: %v", err)
	}
	if err := SupersedeAgentRun(runID); err != nil {
		t.Fatalf("SupersedeAgentRun: %v", err)
	}

	if run := mustGetRun(t, runID); run.Status != AgentRunStatusCompleted {
		t.Fatalf("status = %s, want completed", run.Status)
	}
}

func TestAgentRunHelpers_NilDB(t *testing.T) {
	prev := DB
	DB = nil
	t.Cleanup(func() { DB = prev })

	if err := RecordAgentRunDispatch("r", "i", "p", "m", "t"); err == nil {
		t.Fatal("RecordAgentRunDispatch with nil DB: want error")
	}
	if err := CompleteAgentRun("r", AgentRunMetrics{}, ""); err == nil {
		t.Fatal("CompleteAgentRun with nil DB: want error")
	}
	if err := FailAgentRun("r", "boom"); err == nil {
		t.Fatal("FailAgentRun with nil DB: want error")
	}
	if err := SupersedeAgentRun("r"); err == nil {
		t.Fatal("SupersedeAgentRun with nil DB: want error")
	}
}

func TestFailInterruptedAgentRuns(t *testing.T) {
	setupAgentRunsDB(t)

	running, completed, superseded := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, id := range []string{running, completed, superseded} {
		if err := RecordAgentRunDispatch(id, uuid.NewString(), "anthropic", "claude-sonnet-5", ""); err != nil {
			t.Fatalf("RecordAgentRunDispatch: %v", err)
		}
	}
	if err := FinishAgentRun(DB, completed, AgentRunResult{Response: "done"}); err != nil {
		t.Fatalf("FinishAgentRun: %v", err)
	}
	if err := SupersedeAgentRun(superseded); err != nil {
		t.Fatalf("SupersedeAgentRun: %v", err)
	}

	n, err := FailInterruptedAgentRuns("interrupted")
	if err != nil {
		t.Fatalf("FailInterruptedAgentRuns: %v", err)
	}
	if n != 1 {
		t.Errorf("rows changed = %d, want 1", n)
	}

	run := mustGetRun(t, running)
	if run.Status != AgentRunStatusFailed || run.ErrorMessage != "interrupted" || run.CompletedAt == nil {
		t.Errorf("running run = {status %s, error %q, completed_at %v}, want failed/interrupted/set", run.Status, run.ErrorMessage, run.CompletedAt)
	}
	if got := mustGetRun(t, completed).Status; got != AgentRunStatusCompleted {
		t.Errorf("completed run status = %s, want unchanged", got)
	}
	if got := mustGetRun(t, superseded).Status; got != AgentRunStatusSuperseded {
		t.Errorf("superseded run status = %s, want unchanged", got)
	}

	// A second sweep finds nothing.
	if n, _ := FailInterruptedAgentRuns("interrupted"); n != 0 {
		t.Errorf("second sweep changed %d rows, want 0", n)
	}
}

// A run created before dispatch keeps its scope fields; the dispatch only
// stamps the model, and FinishAgentRun stores the work.
func TestBeginAgentRun_DispatchAndFinish(t *testing.T) {
	setupAgentRunsDB(t)

	run := &AgentRun{ScopeUUID: "scope-1", EventUUID: "ev-1", SourceKind: IncidentSourceKindCron, SourceUUID: "job-1"}
	if err := BeginAgentRun(DB, run); err != nil {
		t.Fatalf("BeginAgentRun: %v", err)
	}
	if run.RunID == "" || run.Status != AgentRunStatusRunning {
		t.Fatalf("run = %+v, want generated run_id and running status", run)
	}
	if err := RecordAgentRunDispatch(run.RunID, "scope-1", "anthropic", "claude-sonnet-5", "high"); err != nil {
		t.Fatalf("RecordAgentRunDispatch: %v", err)
	}
	if err := UpdateAgentRunLog(run.RunID, "step 1"); err != nil {
		t.Fatalf("UpdateAgentRunLog: %v", err)
	}
	got := mustGetRun(t, run.RunID)
	if got.Model != "claude-sonnet-5" || got.SourceUUID != "job-1" || got.FullLog != "step 1" {
		t.Fatalf("after dispatch = %+v", got)
	}
	var n int64
	DB.Model(&AgentRun{}).Count(&n)
	if n != 1 {
		t.Fatalf("rows = %d, want 1 (dispatch must update, not insert)", n)
	}

	if err := FinishAgentRun(DB, run.RunID, AgentRunResult{SessionID: "s", FullLog: "full", Response: "answer"}); err != nil {
		t.Fatalf("FinishAgentRun: %v", err)
	}
	got = mustGetRun(t, run.RunID)
	if got.Status != AgentRunStatusCompleted || got.Response != "answer" || got.FullLog != "full" || got.CompletedAt == nil {
		t.Fatalf("after finish = %+v", got)
	}

	latest, err := LatestScopeRun(DB, "scope-1")
	if err != nil || latest == nil || latest.RunID != run.RunID {
		t.Fatalf("LatestScopeRun = %+v, %v", latest, err)
	}
	if none, _ := LatestScopeRun(DB, "other"); none != nil {
		t.Fatalf("LatestScopeRun(other) = %+v, want nil", none)
	}
}

// FinishAgentRun must not relabel a superseded run: the replacement owns
// the scope, and stats exclude displaced work.
func TestFinishAgentRun_KeepsSupersededStatus(t *testing.T) {
	setupAgentRunsDB(t)
	run := &AgentRun{ScopeUUID: "s"}
	if err := BeginAgentRun(DB, run); err != nil {
		t.Fatal(err)
	}
	if err := SupersedeAgentRun(run.RunID); err != nil {
		t.Fatal(err)
	}
	if err := FinishAgentRun(DB, run.RunID, AgentRunResult{Response: "late"}); err != nil {
		t.Fatal(err)
	}
	if got := mustGetRun(t, run.RunID); got.Status != AgentRunStatusSuperseded || got.Response != "late" {
		t.Fatalf("got %+v, want superseded status kept and response stored", got)
	}
}

func TestLatestRunResponses(t *testing.T) {
	setupAgentRunsDB(t)
	for _, r := range []AgentRun{
		{IncidentUUID: "a", Response: "first"},
		{IncidentUUID: "a", Response: "second"},
		{IncidentUUID: "a"}, // newest run has no answer yet
		{IncidentUUID: "b"},
	} {
		r := r
		if err := BeginAgentRun(DB, &r); err != nil {
			t.Fatal(err)
		}
	}
	got, err := LatestRunResponses(DB, []string{"a", "b", "c"})
	if err != nil {
		t.Fatal(err)
	}
	if got["a"] != "second" || len(got) != 1 {
		t.Fatalf("got %v, want only a=second", got)
	}
}

func TestCleanText(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{"empty", "", ""},
		{"plain text unchanged", "line 1\n\tline 2 é 🛠️", "line 1\n\tline 2 é 🛠️"},
		{"nul bytes", "A=1\x00B=2\x00", "A=1\uFFFDB=2\uFFFD"},
		{"invalid utf-8", "a\xffb", "a\uFFFDb"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := CleanText(tt.in); got != tt.want {
				t.Errorf("CleanText(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// SQLite accepts NUL bytes and PostgreSQL does not, so this checks the stored
// text, not the write error.
func TestAgentRunWrites_StoreCleanText(t *testing.T) {
	setupAgentRunsDB(t)
	runID := uuid.NewString()
	if err := BeginAgentRun(DB, &AgentRun{RunID: runID, ScopeUUID: uuid.NewString()}); err != nil {
		t.Fatalf("BeginAgentRun: %v", err)
	}

	if err := UpdateAgentRunLog(runID, "log\x00"); err != nil {
		t.Fatalf("UpdateAgentRunLog: %v", err)
	}
	if got := mustGetRun(t, runID).FullLog; got != "log\uFFFD" {
		t.Errorf("streamed full_log = %q", got)
	}

	if err := FailAgentRun(runID, "err\x00"); err != nil {
		t.Fatalf("FailAgentRun: %v", err)
	}
	if err := FinishAgentRun(DB, runID, AgentRunResult{FullLog: "full\x00", Response: "answer\xff"}); err != nil {
		t.Fatalf("FinishAgentRun: %v", err)
	}
	run := mustGetRun(t, runID)
	if run.FullLog != "full\uFFFD" || run.Response != "answer\uFFFD" || run.ErrorMessage != "err\uFFFD" {
		t.Errorf("stored full_log = %q, response = %q, error_message = %q", run.FullLog, run.Response, run.ErrorMessage)
	}
	if run.Status != AgentRunStatusCompleted {
		t.Errorf("status = %s, want completed", run.Status)
	}
}

// The alert text is at the head of the log, and the worker has not seen it:
// it is masked here. Marks from the worker keep their code.
func TestAgentRunWrites_MaskSecrets(t *testing.T) {
	const (
		in   = "Alert: login fails with password=hunter2 for app\nDB_PASSWORD=[MASKED:password#1f3a9c]\n"
		want = "Alert: login fails with password=[MASKED:password] for app\nDB_PASSWORD=[MASKED:password#1f3a9c]\n"
	)
	for _, tt := range []struct{ env, want string }{{"", want}, {"0", in}} {
		t.Run("AKMATORI_MASK_SECRETS="+tt.env, func(t *testing.T) {
			t.Setenv("AKMATORI_MASK_SECRETS", tt.env)
			setupAgentRunsDB(t)
			runID := uuid.NewString()
			if err := BeginAgentRun(DB, &AgentRun{RunID: runID, ScopeUUID: uuid.NewString()}); err != nil {
				t.Fatal(err)
			}
			if err := UpdateAgentRunLog(runID, in); err != nil {
				t.Fatal(err)
			}
			if got := mustGetRun(t, runID).FullLog; got != tt.want {
				t.Errorf("streamed full_log = %q", got)
			}
			if err := RecordAgentRunFallback(runID, "p", "m", "", "q/n", in); err != nil {
				t.Fatal(err)
			}
			if err := FailAgentRun(runID, in); err != nil {
				t.Fatal(err)
			}
			if err := FinishAgentRun(DB, runID, AgentRunResult{FullLog: in, Response: in}); err != nil {
				t.Fatal(err)
			}
			run := mustGetRun(t, runID)
			for name, got := range map[string]string{
				"full_log": run.FullLog, "response": run.Response, "error_message": run.ErrorMessage, "fallback_reason": run.FallbackReason,
			} {
				if got != tt.want {
					t.Errorf("%s = %q", name, got)
				}
			}
		})
	}
}

// NUL bytes end a value in /proc/<pid>/environ.
func TestRunText_Environ(t *testing.T) {
	if got, want := RunText("DB_PASSWORD=hunter2\x00DB_HOST=db-01\x00"), "DB_PASSWORD=[MASKED:password]\uFFFDDB_HOST=db-01\uFFFD"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
