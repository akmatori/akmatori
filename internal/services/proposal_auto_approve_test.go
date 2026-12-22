package services

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/akmatori/akmatori/internal/database"
	"gorm.io/gorm"
)

const autoRun = "eval-run-1"

// newAutoApproveTest wires a ProposalService with the real memory and runbook
// services, and stores kinds as the operator's policy (nil = never set). The
// one-time import of the memory files is done.
func newAutoApproveTest(t *testing.T, kinds ...string) (*ProposalService, *gorm.DB) {
	t.Helper()
	db := newProposalTestDB(t)
	if err := db.AutoMigrate(&database.GeneralSettings{}, &database.Skill{}, &database.SystemSetting{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := db.Create(&database.SystemSetting{Key: SystemSettingMemoryDiskIngestedAt, Value: "x"}).Error; err != nil {
		t.Fatalf("seed import flag: %v", err)
	}
	prev := database.DB
	database.DB = db
	t.Cleanup(func() { database.DB = prev })
	if err := db.Create(&database.GeneralSettings{ProposalAutoApproveKinds: kinds}).Error; err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	dir := t.TempDir()
	return NewProposalService(db, NewRunbookService(dir), NewMemoryService(dir), &fakeCrons{}, &fakeSkills{}), db
}

// evaluatorProposal is a proposal as the gateway stores it for autoRun.
func evaluatorProposal(uuid, kind, content string) *database.Proposal {
	return &database.Proposal{
		UUID: uuid, Kind: kind, Title: uuid, ProposedContent: content,
		SourceIncidentUUIDs: database.JSONB{"uuids": []string{"inc-1"}},
		EvaluationRunUUID:   autoRun, CreatedBy: database.ProposalCreatedByEvaluator,
	}
}

func memoryContent(name, body string) string {
	return fmt.Sprintf(`{"scope":"global","type":"fact","name":%q,"description":"d","body":%q}`, name, body)
}

func runAutoApprove(t *testing.T, svc *ProposalService, runUUID string) {
	t.Helper()
	if err := svc.AutoApproveRun(context.Background(), runUUID); err != nil {
		t.Fatalf("AutoApproveRun: %v", err)
	}
}

func wantProposal(t *testing.T, db *gorm.DB, uuid string, status database.ProposalStatus, approvedBy string) database.Proposal {
	t.Helper()
	var p database.Proposal
	if err := db.Where("uuid = ?", uuid).Take(&p).Error; err != nil {
		t.Fatalf("read proposal %s: %v", uuid, err)
	}
	if p.Status != status || p.ApprovedBy != approvedBy {
		t.Errorf("proposal %s = %s by %q (%s), want %s by %q", uuid, p.Status, p.ApprovedBy, p.ApplyError, status, approvedBy)
	}
	return p
}

func TestAutoApprove_AppliesOptedInKinds(t *testing.T) {
	svc, db := newAutoApproveTest(t, database.AutoApprovableProposalKinds()...)
	db.Create(&database.Runbook{ID: 7, Title: "Old", Content: "old"})
	db.Create(&database.Memory{Scope: "global", Type: "fact", Name: "web-1", Description: "d", Body: "b",
		CreatedBy: "agent", IncidentUUID: "inc-0", Evidence: "observed", Claim: "factual"})

	seedProposal(t, db, evaluatorProposal("mem-new", "memory_new",
		`{"scope":"global","type":"fact","name":"db-1","description":"d","body":"login password=hunter2hunter2","evidence":"confirmed"}`))
	memUpdate := evaluatorProposal("mem-update", "memory_update", memoryContent("web-1", "new body"))
	memUpdate.TargetRef, memUpdate.CurrentSnapshot = "global/web-1", memoryContent("web-1", "b")
	seedProposal(t, db, memUpdate)
	seedProposal(t, db, evaluatorProposal("rb-new", "runbook_new", `{"title":"DNS","content":"steps"}`))
	rbUpdate := evaluatorProposal("rb-update", "runbook_update", `{"title":"New","content":"new"}`)
	rbUpdate.TargetRef, rbUpdate.CurrentSnapshot = "7", `{"title":"Old","content":"old"}`
	seedProposal(t, db, rbUpdate)

	runAutoApprove(t, svc, autoRun)

	for _, uuid := range []string{"mem-new", "mem-update", "rb-new", "rb-update"} {
		p := wantProposal(t, db, uuid, database.ProposalStatusApproved, "auto")
		if p.AppliedAt == nil || p.ApplyError != "" {
			t.Errorf("%s: applied_at = %v, apply_error = %q", uuid, p.AppliedAt, p.ApplyError)
		}
	}

	// The memory has agent rights only: not protected, not confirmed, and
	// without the secret.
	var created, updated database.Memory
	db.Where("name = ?", "db-1").Take(&created)
	if created.CreatedBy != MemoryCreatedByAgent || created.Evidence != MemoryEvidenceUnverified || contains(created.Body, "hunter2") {
		t.Errorf("created memory = %+v", created)
	}
	db.Where("name = ?", "web-1").Take(&updated)
	if updated.Body != "new body" || updated.CreatedBy != MemoryCreatedByAgent || updated.IncidentUUID != "inc-0" {
		t.Errorf("updated memory = %+v", updated)
	}
	var rb database.Runbook
	db.Take(&rb, 7)
	if rb.Title != "New" || rb.Content != "new" {
		t.Errorf("runbook = %+v", rb)
	}
	// The old text stays on the row for a manual restore.
	if p := wantProposal(t, db, "rb-update", database.ProposalStatusApproved, "auto"); p.CurrentSnapshot != `{"title":"Old","content":"old"}` {
		t.Errorf("current_snapshot = %s", p.CurrentSnapshot)
	}
}

func TestAutoApprove_DefaultPolicyApprovesNothing(t *testing.T) {
	svc, db := newAutoApproveTest(t)
	seedProposal(t, db, evaluatorProposal("p1", "memory_new", memoryContent("a", "b")))
	runAutoApprove(t, svc, autoRun)
	wantProposal(t, db, "p1", database.ProposalStatusPending, "")

	// The same without a settings row (a fresh install).
	db.Where("1 = 1").Delete(&database.GeneralSettings{})
	runAutoApprove(t, svc, autoRun)
	wantProposal(t, db, "p1", database.ProposalStatusPending, "")
}

// A settings row edited in the database cannot widen the hard-coded kinds.
func TestAutoApprove_TamperedPolicyIgnoresHighRiskKinds(t *testing.T) {
	svc, db := newAutoApproveTest(t, database.ValidProposalKinds()...)
	seedProposal(t, db, evaluatorProposal("cron-new", "cron_new", `{"name":"n","schedule":"0 9 * * 1","prompt":"p"}`))
	seedProposal(t, db, evaluatorProposal("cron-update", "cron_update", `{"name":"n","schedule":"0 9 * * 1","prompt":"p"}`))
	seedProposal(t, db, evaluatorProposal("skill", "skill_prompt_update", `{"skill_name":"s","prompt":"p"}`))
	runAutoApprove(t, svc, autoRun)
	for _, uuid := range []string{"cron-new", "cron-update", "skill"} {
		wantProposal(t, db, uuid, database.ProposalStatusPending, "")
	}

	// The check inside the approve step holds on its own.
	if svc.autoApprove(context.Background(), "cron-new") {
		t.Error("autoApprove must refuse a high-risk kind")
	}
	if name := svc.crons.(*fakeCrons).createdName; name != "" {
		t.Errorf("cron %q was created", name)
	}
}

func TestAutoApprove_LeavesForOperator(t *testing.T) {
	const protectedUpdate = "global/taken"
	update := func(p *database.Proposal) {
		p.Kind, p.TargetRef, p.CurrentSnapshot = "memory_update", protectedUpdate, memoryContent("taken", "b")
	}
	fileID := uint(3)
	cases := map[string]struct {
		change func(*database.Proposal)
		memory *database.Memory
	}{
		"another run":        {change: func(p *database.Proposal) { p.EvaluationRunUUID = "other" }},
		"operator proposal":  {change: func(p *database.Proposal) { p.CreatedBy = "operator" }},
		"kind not in policy": {change: func(p *database.Proposal) { p.Kind = "runbook_new" }},
		"no evidence":        {change: func(p *database.Proposal) { p.SourceIncidentUUIDs = database.JSONB{"uuids": []string{}} }},
		"missing evidence":   {change: func(p *database.Proposal) { p.SourceIncidentUUIDs = nil }},
		"discussed in chat":  {change: func(p *database.Proposal) { p.ChatIncidentUUID = "chat" }},
		"edited draft":       {change: func(p *database.Proposal) { p.CreatedAt = time.Now().Add(-time.Minute); p.UpdatedAt = time.Now() }},
		"unknown scope": {change: func(p *database.Proposal) {
			p.ProposedContent = `{"scope":"ghost","type":"fact","name":"x","description":"d","body":"b"}`
		}},
		"reserved name":        {change: func(p *database.Proposal) { p.ProposedContent = memoryContent("file-x", "b") }},
		"unreadable content":   {change: func(p *database.Proposal) { p.ProposedContent = "nope" }},
		"name collision":       {memory: &database.Memory{CreatedBy: "agent"}},
		"operator memory":      {change: update, memory: &database.Memory{CreatedBy: "operator"}},
		"context file summary": {change: update, memory: &database.Memory{CreatedBy: "agent", SourceFileID: &fileID}},
		"unreadable snapshot": {
			change: func(p *database.Proposal) { update(p); p.CurrentSnapshot = "" },
			memory: &database.Memory{CreatedBy: "agent"},
		},
		"null snapshot": {
			change: func(p *database.Proposal) { update(p); p.CurrentSnapshot = "null" },
			memory: &database.Memory{CreatedBy: "agent"},
		},
		"empty snapshot": {
			change: func(p *database.Proposal) { update(p); p.CurrentSnapshot = "{}" },
			memory: &database.Memory{CreatedBy: "agent"},
		},
		"incomplete snapshot": {
			change: func(p *database.Proposal) {
				update(p)
				p.CurrentSnapshot = `{"scope":"global","type":"fact","name":"taken","description":"d"}`
			},
			memory: &database.Memory{CreatedBy: "agent"},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			svc, db := newAutoApproveTest(t, "memory_new", "memory_update")
			if c.memory != nil {
				c.memory.Scope, c.memory.Name, c.memory.Type = "global", "taken", "fact"
				c.memory.Description, c.memory.Body = "d", "b"
				if err := db.Create(c.memory).Error; err != nil {
					t.Fatal(err)
				}
			}
			p := evaluatorProposal("p1", "memory_new", memoryContent("taken", "new body"))
			if c.change != nil {
				c.change(p)
			}
			seedProposal(t, db, p)
			runAutoApprove(t, svc, autoRun)
			wantProposal(t, db, "p1", database.ProposalStatusPending, "")
			var changed int64
			db.Model(&database.Memory{}).Where("body = ?", "new body").Count(&changed)
			if changed != 0 {
				t.Error("the memory was written")
			}
		})
	}
}

// Proposals without a run link must not match an empty run UUID.
func TestAutoApprove_EmptyRunUUID(t *testing.T) {
	svc, db := newAutoApproveTest(t, "memory_new")
	p := evaluatorProposal("p1", "memory_new", memoryContent("a", "b"))
	p.EvaluationRunUUID = ""
	seedProposal(t, db, p)
	runAutoApprove(t, svc, "")
	wantProposal(t, db, "p1", database.ProposalStatusPending, "")
}

func TestAutoApprove_SkillScope(t *testing.T) {
	svc, db := newAutoApproveTest(t, "memory_new")
	db.Create(&database.Skill{Name: "zabbix-analyst"})
	seedProposal(t, db, evaluatorProposal("p1", "memory_new",
		`{"scope":"zabbix-analyst","type":"fact","name":"x","description":"d","body":"b"}`))
	runAutoApprove(t, svc, autoRun)
	wantProposal(t, db, "p1", database.ProposalStatusApproved, "auto")
}

func TestAutoApprove_MemoryGenerationOff(t *testing.T) {
	svc, db := newAutoApproveTest(t, "memory_new", "runbook_new")
	if err := db.Model(&database.GeneralSettings{}).Where("1 = 1").Update("memory_generation_enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	seedProposal(t, db, evaluatorProposal("mem", "memory_new", memoryContent("a", "b")))
	seedProposal(t, db, evaluatorProposal("rb", "runbook_new", `{"title":"T","content":"C"}`))
	runAutoApprove(t, svc, autoRun)
	wantProposal(t, db, "mem", database.ProposalStatusPending, "")
	wantProposal(t, db, "rb", database.ProposalStatusApproved, "auto")
}

// Until the one-time import has completed, a memory write would sync over the
// files that are only on disk. Memory proposals wait; runbooks do not.
func TestAutoApprove_MemoryImportIncomplete(t *testing.T) {
	for _, kind := range []string{"memory_new", "memory_update"} {
		t.Run(kind, func(t *testing.T) {
			svc, db := newAutoApproveTest(t, kind, "runbook_new")
			if err := db.Where("key = ?", SystemSettingMemoryDiskIngestedAt).Delete(&database.SystemSetting{}).Error; err != nil {
				t.Fatal(err)
			}
			p := evaluatorProposal("mem", kind, memoryContent("web-1", "proposed"))
			if kind == "memory_update" {
				if err := db.Create(&database.Memory{Scope: "global", Type: "fact", Name: "web-1", Description: "d", Body: "b", CreatedBy: "agent"}).Error; err != nil {
					t.Fatal(err)
				}
				p.TargetRef, p.CurrentSnapshot = "global/web-1", memoryContent("web-1", "b")
			}
			seedProposal(t, db, p)
			seedProposal(t, db, evaluatorProposal("rb", "runbook_new", `{"title":"T","content":"C"}`))

			dir := filepath.Join(svc.memories.(*MemoryService).MemoryDir(), MemoryScopeGlobal)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			files := map[string]string{"web-1.md": "edited by hand", "disk-only.md": "not imported"}
			for name, text := range files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			runAutoApprove(t, svc, autoRun)
			wantProposal(t, db, "mem", database.ProposalStatusPending, "")
			wantProposal(t, db, "rb", database.ProposalStatusApproved, "auto")
			for name, text := range files {
				if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != text {
					t.Errorf("%s = %q (%v), want %q", name, got, err, text)
				}
			}

			// Only the missing import held it back.
			if err := db.Create(&database.SystemSetting{Key: SystemSettingMemoryDiskIngestedAt, Value: "x"}).Error; err != nil {
				t.Fatal(err)
			}
			runAutoApprove(t, svc, autoRun)
			wantProposal(t, db, "mem", database.ProposalStatusApproved, "auto")
		})
	}
}

// Oldest first, at most five attempts; a blocked proposal uses no slot.
func TestAutoApprove_CapPerRun(t *testing.T) {
	svc, db := newAutoApproveTest(t, "memory_new")
	base := time.Now().Add(-time.Hour)
	for i := 7; i >= 1; i-- { // inserted newest first
		p := evaluatorProposal(fmt.Sprintf("p%d", i), "memory_new", memoryContent(fmt.Sprintf("m-%d", i), "b"))
		p.CreatedAt = base.Add(time.Duration(i) * time.Minute)
		p.UpdatedAt = p.CreatedAt
		if i == 1 {
			p.SourceIncidentUUIDs = nil
		}
		seedProposal(t, db, p)
	}
	runAutoApprove(t, svc, autoRun)
	wantProposal(t, db, "p1", database.ProposalStatusPending, "")
	for i := 2; i <= 6; i++ {
		wantProposal(t, db, fmt.Sprintf("p%d", i), database.ProposalStatusApproved, "auto")
	}
	wantProposal(t, db, "p7", database.ProposalStatusPending, "")
}

// A failed or stale proposal ends like a manual approve and is not tried
// again without an operator.
func TestAutoApprove_FailureAndStale(t *testing.T) {
	svc, db := newAutoApproveTest(t, "runbook_new", "runbook_update")
	calls := 0
	runbooks := &fakeRunbooks{
		createFn: func(string, string) (*database.Runbook, error) {
			calls++
			if calls == 1 {
				return nil, errors.New("disk full")
			}
			return &database.Runbook{}, nil
		},
		live: map[uint]*database.Runbook{7: {ID: 7, Title: "Old", Content: "changed by an operator"}},
	}
	svc.runbooks = runbooks
	seedProposal(t, db, evaluatorProposal("fails", "runbook_new", `{"title":"T","content":"C"}`))
	stale := evaluatorProposal("stale", "runbook_update", `{"title":"New","content":"new"}`)
	stale.TargetRef, stale.CurrentSnapshot = "7", `{"title":"Old","content":"old"}`
	seedProposal(t, db, stale)

	runAutoApprove(t, svc, autoRun)
	runAutoApprove(t, svc, autoRun)

	if p := wantProposal(t, db, "fails", database.ProposalStatusApplyFailed, "auto"); p.ApplyError != "disk full" {
		t.Errorf("apply_error = %q", p.ApplyError)
	}
	if calls != 1 {
		t.Errorf("CreateRunbook calls = %d, want 1 (no automatic retry)", calls)
	}
	wantProposal(t, db, "stale", database.ProposalStatusSuperseded, "auto")
	if len(runbooks.updated) != 0 {
		t.Error("a stale proposal was applied")
	}

	// An operator can retry; the row then says so.
	if _, err := svc.Approve(context.Background(), "fails", time.Time{}); err != nil {
		t.Fatalf("retry: %v", err)
	}
	wantProposal(t, db, "fails", database.ProposalStatusApproved, "operator")
}

// A manual click while the auto-approve applies the same proposal waits and
// is refused: the runbook is created once.
func TestAutoApprove_ConcurrentManualApprove(t *testing.T) {
	svc, db := newAutoApproveTest(t, "runbook_new")
	manual := make(chan error, 1)
	calls := 0
	svc.runbooks = &fakeRunbooks{createFn: func(string, string) (*database.Runbook, error) {
		calls++
		if calls == 1 {
			go func() {
				_, err := svc.Approve(context.Background(), "p1", time.Time{})
				manual <- err
			}()
			select {
			case err := <-manual:
				t.Errorf("manual approve did not wait for the running apply (err %v)", err)
				manual <- err
			case <-time.After(50 * time.Millisecond):
			}
		}
		return &database.Runbook{}, nil
	}}
	seedProposal(t, db, evaluatorProposal("p1", "runbook_new", `{"title":"T","content":"C"}`))
	runAutoApprove(t, svc, autoRun)
	if err := <-manual; !errors.Is(err, ErrProposalNotApprovable) {
		t.Errorf("manual approve err = %v, want ErrProposalNotApprovable", err)
	}
	if calls != 1 {
		t.Errorf("CreateRunbook calls = %d, want 1", calls)
	}
	wantProposal(t, db, "p1", database.ProposalStatusApproved, "auto")
}

// A decision about the pending proposal is not a retry: when the automatic
// attempt fails first, the operator has to look at the failure. That holds for
// a click that waits for the attempt, and for a page that still shows pending.
func TestAutoApprove_FailedAttemptNeedsFreshDecision(t *testing.T) {
	decisions := map[string]func(*ProposalService, time.Time) error{
		"approve": func(svc *ProposalService, at time.Time) error {
			_, err := svc.Approve(context.Background(), "p1", at)
			return err
		},
		"reject": func(svc *ProposalService, at time.Time) error {
			_, err := svc.Reject("p1", at)
			return err
		},
	}
	for name, decide := range decisions {
		t.Run(name, func(t *testing.T) {
			svc, db := newAutoApproveTest(t, "runbook_new")
			seedProposal(t, db, evaluatorProposal("p1", "runbook_new", `{"title":"T","content":"C"}`))
			pending, err := svc.GetProposal("p1")
			if err != nil {
				t.Fatal(err)
			}
			queued := make(chan error, 1)
			calls := 0
			svc.runbooks = &fakeRunbooks{createFn: func(string, string) (*database.Runbook, error) {
				calls++
				if calls > 1 {
					return nil, errors.New("disk full")
				}
				// The automatic attempt fails only after the decision has read
				// the pending version. This goroutine reads nothing meanwhile,
				// so the next proposal query is the decision's.
				read := make(chan struct{})
				var once sync.Once
				if err := db.Callback().Query().After("gorm:query").Register("test:decision_read", func(tx *gorm.DB) {
					if tx.Statement.Table == "proposals" {
						once.Do(func() { close(read) })
					}
				}); err != nil {
					t.Error(err)
				}
				go func() { queued <- decide(svc, time.Time{}) }()
				select {
				case <-read:
				case <-time.After(10 * time.Second):
					t.Error("the decision did not read the proposal while the apply was running")
				}
				return nil, errors.New("disk full")
			}}
			runAutoApprove(t, svc, autoRun)

			if err := <-queued; !errors.Is(err, ErrProposalNotApprovable) {
				t.Errorf("queued: err = %v, want ErrProposalNotApprovable", err)
			}
			if err := decide(svc, pending.UpdatedAt); !errors.Is(err, ErrProposalNotApprovable) {
				t.Errorf("old page: err = %v, want ErrProposalNotApprovable", err)
			}
			if calls != 1 {
				t.Errorf("CreateRunbook calls = %d, want 1", calls)
			}
			failed := wantProposal(t, db, "p1", database.ProposalStatusApplyFailed, "auto")

			// After a look at the failure the decision holds.
			svc.runbooks = &fakeRunbooks{}
			if err := decide(svc, failed.UpdatedAt); err != nil {
				t.Errorf("fresh decision: %v", err)
			}
		})
	}
}

// The claim is a conditional UPDATE: a row that another writer decided or
// edited since it was read is not applied.
func TestApproveLocked_RowChangedSinceRead(t *testing.T) {
	for name, change := range map[string]map[string]interface{}{
		"decided": {"status": database.ProposalStatusRejected},
		"edited":  {"proposed_content": `{"title":"T","content":"edited"}`},
	} {
		t.Run(name, func(t *testing.T) {
			svc, db := newAutoApproveTest(t)
			runbooks := &fakeRunbooks{}
			svc.runbooks = runbooks
			seedProposal(t, db, evaluatorProposal("p1", "runbook_new", `{"title":"T","content":"C"}`))
			p, err := svc.GetProposal("p1")
			if err != nil {
				t.Fatal(err)
			}
			if err := db.Model(&database.Proposal{}).Where("uuid = ?", "p1").Updates(change).Error; err != nil {
				t.Fatal(err)
			}
			if _, err := svc.approveLocked(context.Background(), p, database.ProposalApprovedByAuto); !errors.Is(err, ErrProposalNotApprovable) {
				t.Errorf("err = %v, want ErrProposalNotApprovable", err)
			}
			if len(runbooks.created) != 0 {
				t.Error("the proposal was applied")
			}
		})
	}
}

// During the apply the row is out of pending, so the gateway accepts no draft
// edit, and readers do not see a failure.
func TestApprove_ClaimsRowBeforeApply(t *testing.T) {
	svc, db := newAutoApproveTest(t)
	svc.runbooks = &fakeRunbooks{createFn: func(string, string) (*database.Runbook, error) {
		wantProposal(t, db, "p1", database.ProposalStatusApplying, "operator")
		if p, err := svc.GetProposal("p1"); err != nil || p.Status != database.ProposalStatusApplying || p.ApplyError != "" {
			t.Errorf("read during the apply = %+v (%v)", p, err)
		}
		if _, n, err := svc.ListProposals("apply_failed", "", 10, 0); err != nil || n != 0 {
			t.Errorf("failed proposals during the apply = %d (%v), want 0", n, err)
		}
		return &database.Runbook{}, nil
	}}
	// A retry: the error of the last attempt is gone while the new one runs.
	p := evaluatorProposal("p1", "runbook_new", `{"title":"T","content":"C"}`)
	p.Status, p.ApplyError = database.ProposalStatusApplyFailed, "disk full"
	seedProposal(t, db, p)
	if _, err := svc.Approve(context.Background(), "p1", time.Time{}); err != nil {
		t.Fatal(err)
	}
	wantProposal(t, db, "p1", database.ProposalStatusApproved, "operator")
}

// An apply without an outcome ends as a failure that only an operator retries.
func TestApprove_InterruptedApply(t *testing.T) {
	interrupted := func(t *testing.T, svc *ProposalService, db *gorm.DB) {
		t.Helper()
		if p := wantProposal(t, db, "p1", database.ProposalStatusApplyFailed, "auto"); p.ApplyError != proposalApplyInterrupted {
			t.Errorf("apply_error = %q", p.ApplyError)
		}
		svc.runbooks = &fakeRunbooks{}
		runAutoApprove(t, svc, autoRun)
		wantProposal(t, db, "p1", database.ProposalStatusApplyFailed, "auto")
		if _, err := svc.Approve(context.Background(), "p1", time.Time{}); err != nil {
			t.Fatalf("retry: %v", err)
		}
		wantProposal(t, db, "p1", database.ProposalStatusApproved, "operator")
	}
	t.Run("restart", func(t *testing.T) {
		svc, db := newAutoApproveTest(t, "runbook_new")
		p := evaluatorProposal("p1", "runbook_new", `{"title":"T","content":"C"}`)
		p.Status, p.ApprovedBy = database.ProposalStatusApplying, "auto"
		seedProposal(t, db, p)
		seedProposal(t, db, evaluatorProposal("p2", "memory_new", memoryContent("a", "b")))
		if err := svc.ResetInterrupted(); err != nil {
			t.Fatal(err)
		}
		wantProposal(t, db, "p2", database.ProposalStatusPending, "")
		interrupted(t, svc, db)
	})
	t.Run("panic", func(t *testing.T) {
		svc, db := newAutoApproveTest(t, "runbook_new")
		svc.runbooks = &fakeRunbooks{createFn: func(string, string) (*database.Runbook, error) { panic("boom") }}
		seedProposal(t, db, evaluatorProposal("p1", "runbook_new", `{"title":"T","content":"C"}`))
		func() {
			defer func() {
				if recover() == nil {
					t.Error("no panic")
				}
			}()
			_ = svc.AutoApproveRun(context.Background(), autoRun)
		}()
		interrupted(t, svc, db)
	})
}

// A legacy memory without an author is agent-writable; the automatic update
// makes the agent its author.
func TestAutoApprove_LegacyMemoryGetsAuthor(t *testing.T) {
	for name, author := range map[string]interface{}{"empty": "", "null": nil} {
		t.Run(name, func(t *testing.T) {
			svc, db := newAutoApproveTest(t, "memory_update")
			db.Create(&database.Memory{Scope: "global", Type: "fact", Name: "web-1", Description: "d", Body: "b"})
			if err := db.Model(&database.Memory{}).Where("name = ?", "web-1").UpdateColumn("created_by", author).Error; err != nil {
				t.Fatal(err)
			}
			p := evaluatorProposal("p1", "memory_update", memoryContent("web-1", "new body"))
			p.TargetRef, p.CurrentSnapshot = "global/web-1", memoryContent("web-1", "b")
			seedProposal(t, db, p)
			runAutoApprove(t, svc, autoRun)
			wantProposal(t, db, "p1", database.ProposalStatusApproved, "auto")
			var m database.Memory
			db.Where("name = ?", "web-1").Take(&m)
			if m.Body != "new body" || m.CreatedBy != MemoryCreatedByAgent {
				t.Errorf("memory = %+v", m)
			}
		})
	}
}

// The protection is in the UPDATE, so an operator who takes the memory over
// after the check still wins.
func TestUpdateAgentMemory_Protection(t *testing.T) {
	svc, db := newAutoApproveTest(t)
	db.Create(&database.Memory{Scope: "global", Type: "fact", Name: "web-1", Description: "d", Body: "b", CreatedBy: "operator"})
	var read database.Memory
	db.Where("name = ?", "web-1").Take(&read)
	for _, name := range []string{"web-1", "gone"} {
		_, err := svc.memories.UpdateAgentMemory(&database.Memory{Scope: "global", Type: "fact", Name: name, Description: "d", Body: "new"}, &read)
		if !errors.Is(err, ErrMemoryProtected) {
			t.Errorf("%s: err = %v, want ErrMemoryProtected", name, err)
		}
	}
	var m database.Memory
	db.Where("name = ?", "web-1").Take(&m)
	if m.Body != "b" {
		t.Errorf("operator memory changed: %+v", m)
	}
}

// An update that changes nothing must not move the memory up in the manifest.
func TestUpdateAgentMemory_UnchangedKeepsUpdatedAt(t *testing.T) {
	old := time.Now().Add(-48 * time.Hour).Truncate(time.Microsecond)
	stored := database.Memory{Scope: "global", Type: "fact", Name: "web-1", Description: "d", Body: "b",
		Evidence: "observed", Claim: "factual", CreatedBy: "agent", UpdatedAt: old}
	for name, tc := range map[string]struct {
		columns map[string]interface{} // stored before the update
		change  func(*database.Memory)
		kept    bool
	}{
		"identical":                {kept: true},
		"legacy row gets an owner": {columns: map[string]interface{}{"created_by": nil}, kept: true},
		"new body":                 {change: func(m *database.Memory) { m.Body = "new" }},
		"new evidence":             {change: func(m *database.Memory) { m.Evidence = "unverified" }},
		"new note":                 {change: func(m *database.Memory) { m.EvidenceNote = "seen again" }},
	} {
		t.Run(name, func(t *testing.T) {
			svc, db := newAutoApproveTest(t)
			row := stored
			if err := db.Create(&row).Error; err != nil {
				t.Fatal(err)
			}
			if tc.columns != nil {
				if err := db.Model(&database.Memory{}).Where("id = ?", row.ID).UpdateColumns(tc.columns).Error; err != nil {
					t.Fatal(err)
				}
			}
			var read database.Memory
			if err := db.Take(&read, row.ID).Error; err != nil {
				t.Fatal(err)
			}
			m := stored
			if tc.change != nil {
				tc.change(&m)
			}
			saved, err := svc.memories.UpdateAgentMemory(&m, &read)
			if err != nil {
				t.Fatal(err)
			}
			if saved.UpdatedAt.Equal(old) != tc.kept {
				t.Errorf("updated_at = %v (was %v), want kept = %v", saved.UpdatedAt, old, tc.kept)
			}
			if saved.CreatedBy != MemoryCreatedByAgent || saved.Body != m.Body {
				t.Errorf("memory = %+v", saved)
			}
		})
	}
}

// racingMemories runs a concurrent write right before the UPDATE.
type racingMemories struct {
	MemoryManager
	write func()
}

func (r *racingMemories) UpdateAgentMemory(m, read *database.Memory) (*database.Memory, error) {
	r.write()
	return r.MemoryManager.UpdateAgentMemory(m, read)
}

// A memory that another writer changes after the staleness check keeps the
// newer contents, and the proposal is superseded.
func TestAutoApprove_MemoryChangedAfterStaleCheck(t *testing.T) {
	writes := map[string]func(*gorm.DB) error{
		"edited": func(db *gorm.DB) error {
			return db.Model(&database.Memory{}).Where("name = ?", "web-1").Update("body", "newer").Error
		},
		"note without updated_at": func(db *gorm.DB) error {
			return db.Model(&database.Memory{}).Where("name = ?", "web-1").UpdateColumn("evidence_note", "newer").Error
		},
		"deleted": func(db *gorm.DB) error {
			return db.Where("name = ?", "web-1").Delete(&database.Memory{}).Error
		},
	}
	setup := func(t *testing.T) (*ProposalService, *gorm.DB) {
		svc, db := newAutoApproveTest(t, "memory_update")
		if err := db.Create(&database.Memory{Scope: "global", Type: "fact", Name: "web-1", Description: "d", Body: "b", CreatedBy: "agent"}).Error; err != nil {
			t.Fatal(err)
		}
		p := evaluatorProposal("p1", "memory_update", memoryContent("web-1", "proposed"))
		p.TargetRef = "global/web-1"
		p.CurrentSnapshot = `{"scope":"global","type":"fact","name":"web-1","description":"d","body":"b","evidence_note":""}`
		seedProposal(t, db, p)
		return svc, db
	}
	wantKept := func(t *testing.T, db *gorm.DB) {
		t.Helper()
		var n int64
		db.Model(&database.Memory{}).Where("body = ?", "proposed").Count(&n)
		if n != 0 {
			t.Error("the newer memory was overwritten")
		}
	}
	for name, write := range writes {
		t.Run(name+" before the update", func(t *testing.T) {
			svc, db := setup(t)
			svc.memories = &racingMemories{MemoryManager: svc.memories, write: func() {
				if err := write(db); err != nil {
					t.Error(err)
				}
			}}
			runAutoApprove(t, svc, autoRun)
			if p := wantProposal(t, db, "p1", database.ProposalStatusSuperseded, "auto"); p.ApplyError != "" {
				t.Errorf("apply_error = %q", p.ApplyError)
			}
			wantKept(t, db)
		})
		t.Run(name+" before the apply", func(t *testing.T) {
			svc, db := setup(t)
			p, err := svc.GetProposal("p1")
			if err != nil {
				t.Fatal(err)
			}
			if err := write(db); err != nil {
				t.Fatal(err)
			}
			if err := svc.apply(context.Background(), p, database.ProposalApprovedByAuto); !errors.Is(err, ErrProposalStale) {
				t.Errorf("err = %v, want ErrProposalStale", err)
			}
			wantKept(t, db)
		})
	}
}

// racingRunbooks runs a concurrent write right before the automatic one.
type racingRunbooks struct {
	RunbookManager
	write func()
}

func (r *racingRunbooks) UpdateRunbookIfUnchanged(read *database.Runbook, title, content string) (*database.Runbook, error) {
	r.write()
	return r.RunbookManager.UpdateRunbookIfUnchanged(read, title, content)
}

func (r *racingRunbooks) CreateRunbookIfTitleFree(title, content string) (*database.Runbook, error) {
	r.write()
	return r.RunbookManager.CreateRunbookIfTitleFree(title, content)
}

// A title that an operator gives to another runbook after the title check is
// not duplicated; the operator decides about the failed proposal.
func TestAutoApprove_RunbookTitleTakenAfterCheck(t *testing.T) {
	writes := map[string]func(RunbookManager) error{
		"created": func(m RunbookManager) error { _, err := m.CreateRunbook("dns", "operator"); return err },
		"renamed": func(m RunbookManager) error { _, err := m.UpdateRunbook(8, "dns", "operator"); return err },
	}
	for name, write := range writes {
		for _, kind := range []string{"runbook_new", "runbook_update"} {
			t.Run(kind+" "+name, func(t *testing.T) {
				svc, db := newAutoApproveTest(t, kind)
				db.Create(&database.Runbook{ID: 7, Title: "Old", Content: "old"})
				db.Create(&database.Runbook{ID: 8, Title: "Other", Content: "other"})
				real := svc.runbooks
				svc.runbooks = &racingRunbooks{RunbookManager: real, write: func() {
					if err := write(real); err != nil {
						t.Error(err)
					}
				}}
				p := evaluatorProposal("p1", kind, `{"title":"DNS","content":"proposed"}`)
				if kind == "runbook_update" {
					p.TargetRef, p.CurrentSnapshot = "7", `{"title":"Old","content":"old"}`
				}
				seedProposal(t, db, p)
				runAutoApprove(t, svc, autoRun)
				if p := wantProposal(t, db, "p1", database.ProposalStatusApplyFailed, "auto"); p.ApplyError != ErrRunbookTitleTaken.Error() {
					t.Errorf("apply_error = %q", p.ApplyError)
				}
				var n int64
				db.Model(&database.Runbook{}).Where("content = ?", "proposed").Count(&n)
				if n != 0 {
					t.Error("a second runbook with the title was written")
				}
			})
		}
	}
}

// A runbook that an operator saves or deletes after the staleness check is
// not overwritten, and the proposal is superseded.
func TestAutoApprove_RunbookChangedAfterStaleCheck(t *testing.T) {
	writes := map[string]func(RunbookManager) error{
		"content": func(m RunbookManager) error { _, err := m.UpdateRunbook(7, "Old", "newer"); return err },
		"title":   func(m RunbookManager) error { _, err := m.UpdateRunbook(7, "Newer", "old"); return err },
		"deleted": func(m RunbookManager) error { return m.DeleteRunbook(7) },
	}
	for name, write := range writes {
		t.Run(name, func(t *testing.T) {
			svc, db := newAutoApproveTest(t, "runbook_update")
			if err := db.Create(&database.Runbook{ID: 7, Title: "Old", Content: "old"}).Error; err != nil {
				t.Fatal(err)
			}
			real := svc.runbooks
			svc.runbooks = &racingRunbooks{RunbookManager: real, write: func() {
				if err := write(real); err != nil {
					t.Error(err)
				}
			}}
			p := evaluatorProposal("p1", "runbook_update", `{"title":"Proposed","content":"proposed"}`)
			p.TargetRef, p.CurrentSnapshot = "7", `{"title":"Old","content":"old"}`
			seedProposal(t, db, p)
			runAutoApprove(t, svc, autoRun)
			if p := wantProposal(t, db, "p1", database.ProposalStatusSuperseded, "auto"); p.ApplyError != "" {
				t.Errorf("apply_error = %q", p.ApplyError)
			}
			var n int64
			db.Model(&database.Runbook{}).Where("title = ? OR content = ?", "Proposed", "proposed").Count(&n)
			if n != 0 {
				t.Error("the newer runbook was overwritten")
			}
		})
	}
}

// failingSyncMemories stores the memory and then reports a failed file sync.
type failingSyncMemories struct{ MemoryManager }

func (f *failingSyncMemories) CreateMemory(m *database.Memory) (*database.Memory, error) {
	if _, err := f.MemoryManager.CreateMemory(m); err != nil {
		return nil, err
	}
	return nil, errors.New("memory created but file sync failed")
}

// recordingRefresher stores how many memories each refresh could see.
type recordingRefresher struct {
	db   *gorm.DB
	seen []int64
}

func (r *recordingRefresher) RefreshAfterMemoryChange(string) {
	var n int64
	r.db.Model(&database.Memory{}).Count(&n)
	r.seen = append(r.seen, n)
}

// The SKILL.md manifests are refreshed once, after all writes of the run.
func TestAutoApprove_RefreshesManifestsAfterWrites(t *testing.T) {
	cases := map[string]struct {
		kinds    []string
		failSync bool
		status   database.ProposalStatus
		want     int
	}{
		"written":          {kinds: []string{"memory_new"}, status: database.ProposalStatusApproved, want: 1},
		"file sync failed": {kinds: []string{"memory_new"}, failSync: true, status: database.ProposalStatusApplyFailed, want: 1},
		"nothing applied":  {status: database.ProposalStatusPending},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			svc, db := newAutoApproveTest(t, c.kinds...)
			if c.failSync {
				svc.memories = &failingSyncMemories{svc.memories}
			}
			refresher := &recordingRefresher{db: db}
			svc.SetManifestRefresher(refresher)
			seedProposal(t, db, evaluatorProposal("p1", "memory_new", memoryContent("a", "b")))
			seedProposal(t, db, evaluatorProposal("p2", "memory_new", memoryContent("c", "d")))
			runAutoApprove(t, svc, autoRun)
			for _, uuid := range []string{"p1", "p2"} {
				var p database.Proposal
				db.Where("uuid = ?", uuid).Take(&p)
				if p.Status != c.status {
					t.Errorf("%s = %s, want %s", uuid, p.Status, c.status)
				}
			}
			if len(refresher.seen) != c.want || (c.want == 1 && refresher.seen[0] != 2) {
				t.Errorf("memories seen by the refreshes = %v, want %d refresh after both writes", refresher.seen, c.want)
			}
		})
	}
}

// The first operator message blocks the auto-approve before a chat scope is
// linked, and makes an approve that already read the row lose.
func TestAutoApprove_OperatorMessageWins(t *testing.T) {
	svc, db := newAutoApproveTest(t, "runbook_new")
	seedProposal(t, db, evaluatorProposal("p1", "runbook_new", `{"title":"T","content":"C"}`))
	read, err := svc.GetProposal("p1")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.AppendChatMessage("p1", "operator", "make it shorter"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.approveLocked(context.Background(), read, database.ProposalApprovedByAuto); !errors.Is(err, ErrProposalNotApprovable) {
		t.Errorf("err = %v, want ErrProposalNotApprovable", err)
	}
	runAutoApprove(t, svc, autoRun)
	wantProposal(t, db, "p1", database.ProposalStatusPending, "")

	// A stored message blocks on its own, without the timestamp.
	if err := db.Model(&database.Proposal{}).Where("uuid = ?", "p1").UpdateColumn("updated_at", gorm.Expr("created_at")).Error; err != nil {
		t.Fatal(err)
	}
	runAutoApprove(t, svc, autoRun)
	wantProposal(t, db, "p1", database.ProposalStatusPending, "")
}

// A message that arrives during the apply waits, and is refused when the
// proposal was approved.
func TestAppendChatMessage_DuringApply(t *testing.T) {
	svc, db := newAutoApproveTest(t, "runbook_new")
	sent := make(chan error, 1)
	svc.runbooks = &fakeRunbooks{createFn: func(string, string) (*database.Runbook, error) {
		go func() { sent <- svc.AppendChatMessage("p1", "operator", "wait") }()
		select {
		case err := <-sent:
			t.Errorf("the message did not wait for the running apply (err %v)", err)
			sent <- err
		case <-time.After(50 * time.Millisecond):
		}
		return &database.Runbook{}, nil
	}}
	seedProposal(t, db, evaluatorProposal("p1", "runbook_new", `{"title":"T","content":"C"}`))
	runAutoApprove(t, svc, autoRun)
	if err := <-sent; !errors.Is(err, ErrProposalNotApprovable) {
		t.Errorf("err = %v, want ErrProposalNotApprovable", err)
	}
	wantProposal(t, db, "p1", database.ProposalStatusApproved, "auto")
	if msgs, err := svc.ListChatMessages("p1"); err != nil || len(msgs) != 0 {
		t.Errorf("messages = %v (%v), want none", msgs, err)
	}
}

// A settings change while an earlier proposal is applied holds for the rest
// of the run.
func TestAutoApprove_PolicyChangedDuringRun(t *testing.T) {
	cases := map[string]func(*gorm.DB) error{
		"kind removed": func(db *gorm.DB) error {
			return db.Model(&database.GeneralSettings{}).Where("1 = 1").
				Update("proposal_auto_approve_kinds", database.StringList{"runbook_new"}).Error
		},
		"memory generation off": func(db *gorm.DB) error {
			return db.Model(&database.GeneralSettings{}).Where("1 = 1").Update("memory_generation_enabled", false).Error
		},
		"settings unreadable": func(db *gorm.DB) error {
			return db.Migrator().DropTable(&database.GeneralSettings{})
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			svc, db := newAutoApproveTest(t, "runbook_new", "memory_new")
			svc.runbooks = &fakeRunbooks{createFn: func(string, string) (*database.Runbook, error) {
				return &database.Runbook{}, change(db)
			}}
			seedProposal(t, db, evaluatorProposal("first", "runbook_new", `{"title":"T","content":"C"}`))
			seedProposal(t, db, evaluatorProposal("second", "memory_new", memoryContent("a", "b")))
			runAutoApprove(t, svc, autoRun)
			wantProposal(t, db, "first", database.ProposalStatusApproved, "auto")
			wantProposal(t, db, "second", database.ProposalStatusPending, "")
		})
	}
}

func TestAutoApprove_RunbookLeftForOperator(t *testing.T) {
	const snapshot = `{"title":"Old","content":"old"}`
	cases := map[string]struct{ kind, content, snapshot string }{
		"new with a taken title":     {"runbook_new", `{"title":" dns ","content":"new"}`, ""},
		"rename to a taken title":    {"runbook_update", `{"title":"Dns\n","content":"new"}`, snapshot},
		"null snapshot":              {"runbook_update", `{"title":"New","content":"new"}`, `null`},
		"empty snapshot":             {"runbook_update", `{"title":"New","content":"new"}`, `{}`},
		"snapshot without content":   {"runbook_update", `{"title":"New","content":"new"}`, `{"title":"Old"}`},
		"snapshot with a null title": {"runbook_update", `{"title":"New","content":"new"}`, `{"title":null,"content":"old"}`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			svc, db := newAutoApproveTest(t, "runbook_new", "runbook_update")
			db.Create(&database.Runbook{ID: 7, Title: "Old", Content: "old"})
			db.Create(&database.Runbook{ID: 8, Title: "DNS", Content: "steps"})
			p := evaluatorProposal("p1", c.kind, c.content)
			if c.kind == "runbook_update" {
				p.TargetRef, p.CurrentSnapshot = "7", c.snapshot
			}
			seedProposal(t, db, p)
			runAutoApprove(t, svc, autoRun)
			wantProposal(t, db, "p1", database.ProposalStatusPending, "")
			var changed int64
			db.Model(&database.Runbook{}).Where("content = ?", "new").Count(&changed)
			if changed != 0 {
				t.Error("a runbook was written")
			}
		})
	}
}

// An update that keeps its own title does not collide with itself.
func TestAutoApprove_RunbookUpdateKeepsTitle(t *testing.T) {
	svc, db := newAutoApproveTest(t, "runbook_update")
	db.Create(&database.Runbook{ID: 7, Title: "DNS", Content: "old"})
	p := evaluatorProposal("p1", "runbook_update", `{"title":"DNS","content":"new"}`)
	p.TargetRef, p.CurrentSnapshot = "7", `{"title":"DNS","content":"old"}`
	seedProposal(t, db, p)
	runAutoApprove(t, svc, autoRun)
	wantProposal(t, db, "p1", database.ProposalStatusApproved, "auto")
}

type recordingAutoApprover struct {
	runs []string
	err  error
}

func (r *recordingAutoApprover) AutoApproveRun(_ context.Context, runUUID string) error {
	r.runs = append(r.runs, runUUID)
	return r.err
}

func TestCronRunner_AutoApproveOnlyAfterEvaluatorSuccess(t *testing.T) {
	cases := map[string]struct {
		name     string
		isSystem bool
		setup    func(*CronRunner)
		want     int
		status   string
	}{
		"evaluator":                        {name: "improvement-evaluator", isSystem: true, want: 1, status: "ok"},
		"other system cron":                {name: "Dreaming", isSystem: true, status: "ok"},
		"operator cron with the same name": {name: "improvement-evaluator", status: "ok"},
		"failed run": {name: "improvement-evaluator", isSystem: true, status: "error", setup: func(r *CronRunner) {
			r.runner.(*fakeIncidentRunner).behavior = func(cb IncidentCallback) { cb.OnError("boom") }
		}},
		"superseded run": {name: "improvement-evaluator", isSystem: true, setup: func(r *CronRunner) {
			r.runner.(*fakeIncidentRunner).behavior = func(cb IncidentCallback) { cb.OnSuperseded() }
		}},
		"displaced run": {name: "improvement-evaluator", isSystem: true, setup: func(r *CronRunner) {
			r.runner.(*fakeIncidentRunner).releaseFalse = true
		}},
		"result not stored": {name: "improvement-evaluator", isSystem: true, status: "ok", setup: func(r *CronRunner) {
			r.skills.(*fakeSkillIncidentManager).updateCompleteErr = errors.New("db down")
		}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			runner, db, _, _, _ := setupCronRunnerTest(t)
			// An error from the approver never fails the tick.
			approver := &recordingAutoApprover{err: errors.New("policy unreadable")}
			runner.SetProposalAutoApprover(approver)
			if c.setup != nil {
				c.setup(runner)
			}
			job := database.CronJob{UUID: "job", Name: c.name, Schedule: "0 5 * * *", Prompt: "p", IsSystem: c.isSystem, Enabled: true}
			if err := db.Create(&job).Error; err != nil {
				t.Fatal(err)
			}
			runner.fire(job.ID)

			if len(approver.runs) != c.want {
				t.Fatalf("AutoApproveRun calls = %v, want %d", approver.runs, c.want)
			}
			if c.want == 1 && approver.runs[0] != "test-incident-uuid" {
				t.Errorf("run = %q, want the scope of the tick", approver.runs[0])
			}
			db.Take(&job, job.ID)
			if job.LastRunStatus != c.status {
				t.Errorf("last_run_status = %q, want %q", job.LastRunStatus, c.status)
			}
		})
	}
}
