package services

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/akmatori/akmatori/internal/database"
	"gorm.io/gorm"
)

const autoRun = "eval-run-1"

// newAutoApproveTest wires a ProposalService with the real memory and runbook
// services, and stores kinds as the operator's policy (nil = never set).
func newAutoApproveTest(t *testing.T, kinds ...string) (*ProposalService, *gorm.DB) {
	t.Helper()
	db := newProposalTestDB(t)
	if err := db.AutoMigrate(&database.GeneralSettings{}, &database.Skill{}); err != nil {
		t.Fatalf("migrate: %v", err)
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
	settings := &database.GeneralSettings{ProposalAutoApproveKinds: database.ValidProposalKinds()}
	if svc.autoApprove(context.Background(), "cron-new", settings) {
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
	if _, err := svc.Approve(context.Background(), "fails"); err != nil {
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
				_, err := svc.Approve(context.Background(), "p1")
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
			p, err := svc.getApprovable("p1")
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

// During the apply the row is out of pending, so a crash leaves it for an
// operator and the gateway accepts no draft edit.
func TestApprove_ClaimsRowBeforeApply(t *testing.T) {
	svc, db := newAutoApproveTest(t)
	svc.runbooks = &fakeRunbooks{createFn: func(string, string) (*database.Runbook, error) {
		if p := wantProposal(t, db, "p1", database.ProposalStatusApplyFailed, "operator"); p.ApplyError != proposalApplyInterrupted {
			t.Errorf("apply_error during apply = %q", p.ApplyError)
		}
		return &database.Runbook{}, nil
	}}
	seedProposal(t, db, evaluatorProposal("p1", "runbook_new", `{"title":"T","content":"C"}`))
	if _, err := svc.Approve(context.Background(), "p1"); err != nil {
		t.Fatal(err)
	}
	wantProposal(t, db, "p1", database.ProposalStatusApproved, "operator")
}

// The protection is in the UPDATE, so an operator who takes the memory over
// after the check still wins.
func TestUpdateAgentMemory_Protection(t *testing.T) {
	svc, db := newAutoApproveTest(t)
	db.Create(&database.Memory{Scope: "global", Type: "fact", Name: "web-1", Description: "d", Body: "b", CreatedBy: "operator"})
	for _, name := range []string{"web-1", "gone"} {
		_, err := svc.memories.UpdateAgentMemory(&database.Memory{Scope: "global", Type: "fact", Name: name, Description: "d", Body: "new"})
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
