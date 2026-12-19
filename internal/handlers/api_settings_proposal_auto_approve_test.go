package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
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
