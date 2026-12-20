package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/akmatori/akmatori/internal/database"
	"github.com/akmatori/akmatori/internal/testhelpers"
)

func TestHandleGeneralSettings_ProposalAutoApproveKinds(t *testing.T) {
	testhelpers.NewGlobalSQLiteDB(t, &database.GeneralSettings{})
	h := NewAPIHandler(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	// Never set: an empty list, not null.
	rec := httptest.NewRecorder()
	h.handleGeneralSettings(rec, httptest.NewRequest(http.MethodGet, "/api/settings/general", nil))
	var got map[string]interface{}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !reflect.DeepEqual(got["proposal_auto_approve_kinds"], []interface{}{}) {
		t.Errorf("default = %v, want []", got["proposal_auto_approve_kinds"])
	}

	stored := func() []string {
		t.Helper()
		gs, err := database.GetOrCreateGeneralSettings()
		if err != nil {
			t.Fatal(err)
		}
		return gs.ProposalAutoApproveKinds
	}

	all := []string{"memory_new", "memory_update", "runbook_new", "runbook_update"}
	putGeneralSettings(t, h, `{"proposal_auto_approve_kinds": ["runbook_update", "runbook_new", "memory_update", "memory_new", "memory_new"]}`)
	if !reflect.DeepEqual(stored(), all) {
		t.Errorf("stored = %v, want %v", stored(), all)
	}

	// The high-risk kinds and unknown values are refused, also next to a valid one.
	for _, kind := range []string{"cron_new", "cron_update", "skill_prompt_update", "bogus", ""} {
		body, _ := json.Marshal(map[string][]string{"proposal_auto_approve_kinds": {"memory_new", kind}})
		rec := httptest.NewRecorder()
		h.handleGeneralSettings(rec, httptest.NewRequest(http.MethodPut, "/api/settings/general", bytes.NewReader(body)))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "proposal_auto_approve_kinds") {
			t.Errorf("kind %q: status %d: %s", kind, rec.Code, rec.Body.String())
		}
	}

	// Another field, and the refused requests above, leave the list alone.
	putGeneralSettings(t, h, `{"incident_merge_enabled": true}`)
	if !reflect.DeepEqual(stored(), all) {
		t.Errorf("stored = %v, want it unchanged", stored())
	}

	if out := putGeneralSettings(t, h, `{"proposal_auto_approve_kinds": []}`); !reflect.DeepEqual(out["proposal_auto_approve_kinds"], []interface{}{}) {
		t.Errorf("PUT [] response = %v", out["proposal_auto_approve_kinds"])
	}
	if stored() != nil {
		t.Errorf("stored = %v, want none", stored())
	}
}

// A change of one kind keeps the others as stored now, not as the form saw them.
func TestHandleGeneralSettings_ProposalAutoApproveChanges(t *testing.T) {
	testhelpers.NewGlobalSQLiteDB(t, &database.GeneralSettings{})
	h := NewAPIHandler(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	want := func(out map[string]interface{}, kinds ...interface{}) {
		t.Helper()
		if got := out["proposal_auto_approve_kinds"]; !reflect.DeepEqual(got, append([]interface{}{}, kinds...)) {
			t.Errorf("kinds = %v, want %v", got, kinds)
		}
	}

	putGeneralSettings(t, h, `{"proposal_auto_approve_kinds": ["memory_new"]}`)
	// Two open forms: one turns memory_new off, then the other turns runbook_new on.
	want(putGeneralSettings(t, h, `{"proposal_auto_approve_changes": {"memory_new": false}}`))
	want(putGeneralSettings(t, h, `{"proposal_auto_approve_changes": {"runbook_new": true}}`), "runbook_new")
	want(putGeneralSettings(t, h, `{"proposal_auto_approve_changes": {}}`), "runbook_new")

	for _, kind := range []string{"cron_new", "cron_update", "skill_prompt_update", "bogus"} {
		rec := httptest.NewRecorder()
		h.handleGeneralSettings(rec, httptest.NewRequest(http.MethodPut, "/api/settings/general",
			strings.NewReader(`{"proposal_auto_approve_changes": {"memory_new": true, "`+kind+`": true}}`)))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "proposal_auto_approve_changes") {
			t.Errorf("kind %q: status %d: %s", kind, rec.Code, rec.Body.String())
		}
	}
	want(putGeneralSettings(t, h, `{}`), "runbook_new")
}

// Concurrent changes of different kinds are all kept.
func TestHandleGeneralSettings_ProposalAutoApproveConcurrentChanges(t *testing.T) {
	db := testhelpers.NewGlobalSQLiteDB(t, &database.GeneralSettings{})
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1) // an in-memory database is per connection
	h := NewAPIHandler(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	putGeneralSettings(t, h, `{}`) // creates the row
	var wg sync.WaitGroup
	for _, kind := range database.AutoApprovableProposalKinds() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			h.handleGeneralSettings(rec, httptest.NewRequest(http.MethodPut, "/api/settings/general",
				strings.NewReader(`{"proposal_auto_approve_changes": {"`+kind+`": true}}`)))
			if rec.Code != http.StatusOK {
				t.Errorf("%s: status %d: %s", kind, rec.Code, rec.Body.String())
			}
		}()
	}
	wg.Wait()
	gs, err := database.GetOrCreateGeneralSettings()
	if err != nil {
		t.Fatal(err)
	}
	if got := gs.GetProposalAutoApproveKinds(); !reflect.DeepEqual(got, database.AutoApprovableProposalKinds()) {
		t.Errorf("kinds = %v, want all", got)
	}
}

// A forbidden kind in the stored row is not shown, and does not stop the
// operator from turning a valid kind off.
func TestHandleGeneralSettings_ProposalAutoApproveTamperedRow(t *testing.T) {
	db := testhelpers.NewGlobalSQLiteDB(t, &database.GeneralSettings{})
	if err := db.Create(&database.GeneralSettings{ProposalAutoApproveKinds: database.StringList{"memory_new", "cron_new"}}).Error; err != nil {
		t.Fatal(err)
	}
	h := NewAPIHandler(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	rec := httptest.NewRecorder()
	h.handleGeneralSettings(rec, httptest.NewRequest(http.MethodGet, "/api/settings/general", nil))
	var got map[string]interface{}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got["proposal_auto_approve_kinds"], []interface{}{"memory_new"}) {
		t.Errorf("GET = %v, want [memory_new]", got["proposal_auto_approve_kinds"])
	}
	out := putGeneralSettings(t, h, `{"incident_merge_enabled": true}`)
	if !reflect.DeepEqual(out["proposal_auto_approve_kinds"], []interface{}{"memory_new"}) {
		t.Errorf("PUT of another field = %v, want [memory_new]", out["proposal_auto_approve_kinds"])
	}
	out = putGeneralSettings(t, h, `{"proposal_auto_approve_changes": {"memory_new": false}}`)
	if !reflect.DeepEqual(out["proposal_auto_approve_kinds"], []interface{}{}) {
		t.Errorf("PUT = %v, want []", out["proposal_auto_approve_kinds"])
	}
	gs, err := database.GetOrCreateGeneralSettings()
	if err != nil {
		t.Fatal(err)
	}
	if gs.ProposalAutoApproveKinds != nil {
		t.Errorf("stored = %v, want none", gs.ProposalAutoApproveKinds)
	}
}
