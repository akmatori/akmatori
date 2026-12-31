package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/akmatori/akmatori/internal/database"
	"github.com/akmatori/akmatori/internal/services"
)

// mockCronJobManager is a recording stub for services.CronJobManager. It
// keeps tests free from sqlite + scheduler setup so the API surface itself
// (routing, status codes, JSON shapes) is what's under test.
type mockCronJobManager struct {
	jobs []database.CronJob

	listErr   error
	getErr    error
	createErr error
	updateErr error
	deleteErr error
	runErr    error

	lastCreated *database.CronJob
	lastPatch   *services.CronJobUpdate
	lastRunUUID string
	lastTools   services.CronJobTools

	lastLLMConfigID *uint
}

func (m *mockCronJobManager) ListJobs() ([]database.CronJob, error) {
	if m.listErr != nil {
		return nil, m.listErr
	}
	return m.jobs, nil
}

func (m *mockCronJobManager) GetJobByUUID(uuid string) (*database.CronJob, error) {
	if m.getErr != nil {
		return nil, m.getErr
	}
	for i := range m.jobs {
		if m.jobs[i].UUID == uuid {
			out := m.jobs[i]
			return &out, nil
		}
	}
	return nil, services.ErrCronJobNotFound
}

func (m *mockCronJobManager) CreateJob(name, schedule, prompt string, channelUUID string, enabled, postResults bool, tools services.CronJobTools, llmConfigID *uint) (*database.CronJob, error) {
	m.lastTools = tools
	m.lastLLMConfigID = llmConfigID
	if m.createErr != nil {
		return nil, m.createErr
	}
	row := &database.CronJob{
		UUID:         "uuid-" + name,
		Name:         name,
		Schedule:     schedule,
		Prompt:       prompt,
		Enabled:      enabled,
		PostResults:  postResults,
		ToolsEnabled: tools.ToolsEnabled,
		BuiltinTools: database.StringList(tools.BuiltinTools),
	}
	m.lastCreated = row
	m.jobs = append(m.jobs, *row)
	return row, nil
}

func (m *mockCronJobManager) UpdateJob(uuid string, patch services.CronJobUpdate) (*database.CronJob, error) {
	if m.updateErr != nil {
		return nil, m.updateErr
	}
	m.lastPatch = &patch
	for i := range m.jobs {
		if m.jobs[i].UUID == uuid {
			if patch.Name != nil {
				m.jobs[i].Name = *patch.Name
			}
			if patch.Schedule != nil {
				m.jobs[i].Schedule = *patch.Schedule
			}
			out := m.jobs[i]
			return &out, nil
		}
	}
	return nil, services.ErrCronJobNotFound
}

func (m *mockCronJobManager) DeleteJob(uuid string) error {
	if m.deleteErr != nil {
		return m.deleteErr
	}
	for i := range m.jobs {
		if m.jobs[i].UUID == uuid {
			m.jobs = append(m.jobs[:i], m.jobs[i+1:]...)
			return nil
		}
	}
	return services.ErrCronJobNotFound
}

func (m *mockCronJobManager) RunNow(uuid string) error {
	m.lastRunUUID = uuid
	if m.runErr != nil {
		return m.runErr
	}
	for _, j := range m.jobs {
		if j.UUID == uuid {
			return nil
		}
	}
	return services.ErrCronJobNotFound
}

func newHandlerWithCronManager(mgr services.CronJobManager) *APIHandler {
	h := NewAPIHandler(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	h.SetCronJobManager(mgr)
	return h
}

// ===== happy paths =====

func TestHandleCronJobs_ServiceUnavailable(t *testing.T) {
	h := NewAPIHandler(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/api/cron-jobs", nil)
	w := httptest.NewRecorder()
	h.handleCronJobs(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d", w.Code)
	}
}

func TestHandleCronJobs_List(t *testing.T) {
	mgr := &mockCronJobManager{jobs: []database.CronJob{{UUID: "u1", Name: "Daily"}}}
	h := newHandlerWithCronManager(mgr)

	req := httptest.NewRequest(http.MethodGet, "/api/cron-jobs", nil)
	w := httptest.NewRecorder()
	h.handleCronJobs(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	var got []database.CronJob
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(got) != 1 || got[0].UUID != "u1" {
		t.Fatalf("unexpected payload: %+v", got)
	}
}

func TestHandleCronJobs_Create(t *testing.T) {
	mgr := &mockCronJobManager{}
	h := newHandlerWithCronManager(mgr)

	body, _ := json.Marshal(CreateCronJobRequest{
		Name:     "Daily",
		Schedule: "0 9 * * *",
		Prompt:   "Report",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/cron-jobs", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.handleCronJobs(w, req)

	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", w.Code, w.Body.String())
	}
	if mgr.lastCreated == nil || mgr.lastCreated.Name != "Daily" {
		t.Fatalf("CreateJob not invoked correctly: %+v", mgr.lastCreated)
	}
}

func TestHandleCronJobs_Create_InvalidSchedule(t *testing.T) {
	mgr := &mockCronJobManager{createErr: services.ErrInvalidCronSchedule}
	h := newHandlerWithCronManager(mgr)

	body, _ := json.Marshal(CreateCronJobRequest{
		Name:     "Bad",
		Schedule: "not cron",
		Prompt:   "Report",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/cron-jobs", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.handleCronJobs(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
}

func TestHandleCronJobs_Create_MissingChannel(t *testing.T) {
	mgr := &mockCronJobManager{createErr: services.ErrChannelNotFound}
	h := newHandlerWithCronManager(mgr)

	body, _ := json.Marshal(CreateCronJobRequest{
		Name:        "X",
		Schedule:    "0 9 * * *",
		Prompt:      "Report",
		ChannelUUID: "missing",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/cron-jobs", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.handleCronJobs(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing channel, got %d", w.Code)
	}
}

func TestHandleCronJobByUUID_Get(t *testing.T) {
	mgr := &mockCronJobManager{jobs: []database.CronJob{{UUID: "u1", Name: "Daily"}}}
	h := newHandlerWithCronManager(mgr)

	req := httptest.NewRequest(http.MethodGet, "/api/cron-jobs/u1", nil)
	w := httptest.NewRecorder()
	h.handleCronJobByUUID(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
}

func TestHandleCronJobByUUID_NotFound(t *testing.T) {
	mgr := &mockCronJobManager{}
	h := newHandlerWithCronManager(mgr)

	req := httptest.NewRequest(http.MethodGet, "/api/cron-jobs/ghost", nil)
	w := httptest.NewRecorder()
	h.handleCronJobByUUID(w, req)

	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", w.Code)
	}
}

func TestHandleCronJobByUUID_Update(t *testing.T) {
	mgr := &mockCronJobManager{jobs: []database.CronJob{{UUID: "u1", Name: "Daily"}}}
	h := newHandlerWithCronManager(mgr)

	body, _ := json.Marshal(UpdateCronJobRequest{Schedule: ptr("*/15 * * * *")})
	req := httptest.NewRequest(http.MethodPut, "/api/cron-jobs/u1", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.handleCronJobByUUID(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if mgr.lastPatch == nil || mgr.lastPatch.Schedule == nil || *mgr.lastPatch.Schedule != "*/15 * * * *" {
		t.Fatalf("schedule patch not propagated: %+v", mgr.lastPatch)
	}
}

// TestHandleCronJobByUUID_Update_RejectsLegacyModeAndDescription mirrors the
// POST-side guard on the partial-update path. A stale UI patching {"mode":...}
// or {"description":...} would silently no-op without DisallowUnknownFields;
// holding 400 on both ends prevents the legacy fields from leaking back via a
// future request-struct regression.
func TestHandleCronJobByUUID_Update_RejectsLegacyModeAndDescription(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{
			name: "legacy mode field",
			body: `{"mode":"oneshot"}`,
		},
		{
			name: "legacy description field",
			body: `{"description":"stale"}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mgr := &mockCronJobManager{jobs: []database.CronJob{{UUID: "u1", Name: "Daily"}}}
			h := newHandlerWithCronManager(mgr)
			req := httptest.NewRequest(http.MethodPut, "/api/cron-jobs/u1", bytes.NewReader([]byte(tc.body)))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			h.handleCronJobByUUID(w, req)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
			}
			if mgr.lastPatch != nil {
				t.Errorf("update should not have fired on legacy field: %+v", mgr.lastPatch)
			}
		})
	}
}

func TestHandleCronJobByUUID_Delete(t *testing.T) {
	mgr := &mockCronJobManager{jobs: []database.CronJob{{UUID: "u1"}}}
	h := newHandlerWithCronManager(mgr)

	req := httptest.NewRequest(http.MethodDelete, "/api/cron-jobs/u1", nil)
	w := httptest.NewRecorder()
	h.handleCronJobByUUID(w, req)

	if w.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d", w.Code)
	}
}

func TestHandleCronJobByUUID_RunNow(t *testing.T) {
	mgr := &mockCronJobManager{jobs: []database.CronJob{{UUID: "u1"}}}
	h := newHandlerWithCronManager(mgr)

	req := httptest.NewRequest(http.MethodPost, "/api/cron-jobs/u1/run", nil)
	w := httptest.NewRecorder()
	h.handleCronJobByUUID(w, req)

	if w.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", w.Code, w.Body.String())
	}
	if mgr.lastRunUUID != "u1" {
		t.Errorf("RunNow uuid = %q, want u1", mgr.lastRunUUID)
	}
}

func TestHandleCronJobByUUID_RunNow_NotFound(t *testing.T) {
	mgr := &mockCronJobManager{runErr: services.ErrCronJobNotFound}
	h := newHandlerWithCronManager(mgr)

	req := httptest.NewRequest(http.MethodPost, "/api/cron-jobs/ghost/run", nil)
	w := httptest.NewRecorder()
	h.handleCronJobByUUID(w, req)

	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", w.Code)
	}
}

func TestHandleCronJobByUUID_RunNow_WrongMethod(t *testing.T) {
	mgr := &mockCronJobManager{}
	h := newHandlerWithCronManager(mgr)

	req := httptest.NewRequest(http.MethodGet, "/api/cron-jobs/u1/run", nil)
	w := httptest.NewRecorder()
	h.handleCronJobByUUID(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", w.Code)
	}
}

func TestHandleCronJobs_Create_InternalErrorSurface(t *testing.T) {
	mgr := &mockCronJobManager{createErr: errors.New("create cron job: db down")}
	h := newHandlerWithCronManager(mgr)

	body, _ := json.Marshal(CreateCronJobRequest{Name: "X", Schedule: "0 9 * * *", Prompt: "p"})
	req := httptest.NewRequest(http.MethodPost, "/api/cron-jobs", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.handleCronJobs(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 for wrapped DB error, got %d", w.Code)
	}
}

// TestHandleCronJobs_Create_ToolErrorSurfaceAs500 pins that DB errors wrapped
// by the create-time bool pins ("apply tools_enabled=false on create:",
// "apply enabled=false on create:") surface as 500, not 400. Without these
// prefixes in isCronClientError the handler would route an infra outage to
// a 4xx, hiding the failure from monitoring.
func TestHandleCronJobs_Create_ToolErrorSurfaceAs500(t *testing.T) {
	cases := map[string]error{
		"tools_enabled":  errors.New("apply tools_enabled=false on create: db down"),
		"enabled_update": errors.New("apply enabled=false on create: db down"),
	}
	for name, e := range cases {
		t.Run(name, func(t *testing.T) {
			mgr := &mockCronJobManager{createErr: e}
			h := newHandlerWithCronManager(mgr)
			body, _ := json.Marshal(CreateCronJobRequest{Name: "X", Schedule: "0 9 * * *", Prompt: "p"})
			req := httptest.NewRequest(http.MethodPost, "/api/cron-jobs", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			h.handleCronJobs(w, req)
			if w.Code != http.StatusInternalServerError {
				t.Fatalf("expected 500, got %d", w.Code)
			}
		})
	}
}

// TestHandleCronJobs_Update_ToolErrorSurfaceAs500 mirrors the create-side
// regression test for the UPDATE path, where "update cron job:" wraps the
// column update (tool fields included).
func TestHandleCronJobs_Update_ToolErrorSurfaceAs500(t *testing.T) {
	mgr := &mockCronJobManager{updateErr: errors.New("update cron job: db down")}
	h := newHandlerWithCronManager(mgr)
	body, _ := json.Marshal(UpdateCronJobRequest{Name: ptr("X")})
	req := httptest.NewRequest(http.MethodPut, "/api/cron-jobs/u1", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.handleCronJobByUUID(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", w.Code)
	}
}

func ptr[T any](v T) *T { return &v }

// TestHandleCronJobs_List_ServiceError surfaces ListJobs failures as 500.
func TestHandleCronJobs_List_ServiceError(t *testing.T) {
	mgr := &mockCronJobManager{listErr: errors.New("db down")}
	h := newHandlerWithCronManager(mgr)

	req := httptest.NewRequest(http.MethodGet, "/api/cron-jobs", nil)
	w := httptest.NewRecorder()
	h.handleCronJobs(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", w.Code)
	}
}

// TestHandleCronJobs_Create_InvalidJSON guards against malformed payloads.
func TestHandleCronJobs_Create_InvalidJSON(t *testing.T) {
	h := newHandlerWithCronManager(&mockCronJobManager{})
	req := httptest.NewRequest(http.MethodPost, "/api/cron-jobs", bytes.NewReader([]byte("not json")))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.handleCronJobs(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

// TestHandleCronJobs_MethodNotAllowed rejects unsupported verbs.
func TestHandleCronJobs_MethodNotAllowed(t *testing.T) {
	h := newHandlerWithCronManager(&mockCronJobManager{})
	req := httptest.NewRequest(http.MethodPatch, "/api/cron-jobs", nil)
	w := httptest.NewRecorder()
	h.handleCronJobs(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", w.Code)
	}
}

// TestHandleCronJobByUUID_MethodNotAllowed rejects unsupported verbs on the
// per-row endpoint.
func TestHandleCronJobByUUID_MethodNotAllowed(t *testing.T) {
	h := newHandlerWithCronManager(&mockCronJobManager{jobs: []database.CronJob{{UUID: "u1"}}})
	req := httptest.NewRequest(http.MethodPatch, "/api/cron-jobs/u1", nil)
	w := httptest.NewRecorder()
	h.handleCronJobByUUID(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", w.Code)
	}
}

// TestHandleCronJobByUUID_UnknownSubpath returns 404 when the suffix is not
// one of the registered sub-routes.
func TestHandleCronJobByUUID_UnknownSubpath(t *testing.T) {
	h := newHandlerWithCronManager(&mockCronJobManager{})
	req := httptest.NewRequest(http.MethodPost, "/api/cron-jobs/u1/halt", nil)
	w := httptest.NewRecorder()
	h.handleCronJobByUUID(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", w.Code)
	}
}

// TestHandleCronJobByUUID_EmptyUUID rejects requests with an empty path
// segment.
func TestHandleCronJobByUUID_EmptyUUID(t *testing.T) {
	h := newHandlerWithCronManager(&mockCronJobManager{})
	req := httptest.NewRequest(http.MethodGet, "/api/cron-jobs/", nil)
	w := httptest.NewRecorder()
	h.handleCronJobByUUID(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

// TestHandleCronJobByUUID_Update_InvalidJSON guards malformed PUT payloads.
func TestHandleCronJobByUUID_Update_InvalidJSON(t *testing.T) {
	h := newHandlerWithCronManager(&mockCronJobManager{jobs: []database.CronJob{{UUID: "u1"}}})
	req := httptest.NewRequest(http.MethodPut, "/api/cron-jobs/u1", bytes.NewReader([]byte("not json")))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.handleCronJobByUUID(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

// TestHandleCronJobByUUID_Delete_NotFound surfaces ErrCronJobNotFound as 404.
func TestHandleCronJobByUUID_Delete_NotFound(t *testing.T) {
	mgr := &mockCronJobManager{deleteErr: services.ErrCronJobNotFound}
	h := newHandlerWithCronManager(mgr)

	req := httptest.NewRequest(http.MethodDelete, "/api/cron-jobs/ghost", nil)
	w := httptest.NewRecorder()
	h.handleCronJobByUUID(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", w.Code)
	}
}

// TestHandleCronJobByUUID_ServiceUnavailable returns 503 when the cron service
// is unset.
func TestHandleCronJobByUUID_ServiceUnavailable(t *testing.T) {
	h := NewAPIHandler(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/api/cron-jobs/u1", nil)
	w := httptest.NewRecorder()
	h.handleCronJobByUUID(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d", w.Code)
	}
}

// TestHandleCronJobs_Create_ToolFields threads tools_enabled and
// builtin_tools to CreateJob and back into the response.
func TestHandleCronJobs_Create_ToolFields(t *testing.T) {
	mgr := &mockCronJobManager{}
	h := newHandlerWithCronManager(mgr)

	off := false
	builtins := []string{"events", "incidents"}
	body, _ := json.Marshal(CreateCronJobRequest{
		Name: "Daily", Schedule: "0 9 * * *", Prompt: "Report",
		ToolsEnabled: &off, BuiltinTools: &builtins,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/cron-jobs", bytes.NewReader(body))
	w := httptest.NewRecorder()
	h.handleCronJobs(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", w.Code, w.Body.String())
	}
	if mgr.lastTools.ToolsEnabled || !reflect.DeepEqual(mgr.lastTools.BuiltinTools, builtins) {
		t.Fatalf("tool fields not propagated: %+v", mgr.lastTools)
	}
	var got cronJobResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.ToolsEnabled || !reflect.DeepEqual(got.BuiltinTools, builtins) {
		t.Errorf("response tool fields wrong: %+v", got)
	}
}

// TestHandleCronJobs_Create_ToolDefaults: omitted fields mean every
// connector tool and the default built-ins (nil list → service default).
func TestHandleCronJobs_Create_ToolDefaults(t *testing.T) {
	mgr := &mockCronJobManager{}
	h := newHandlerWithCronManager(mgr)
	req := httptest.NewRequest(http.MethodPost, "/api/cron-jobs",
		strings.NewReader(`{"name":"Daily","schedule":"0 9 * * *","prompt":"Report"}`))
	w := httptest.NewRecorder()
	h.handleCronJobs(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", w.Code, w.Body.String())
	}
	if !mgr.lastTools.ToolsEnabled || mgr.lastTools.BuiltinTools != nil {
		t.Errorf("defaults wrong: %+v", mgr.lastTools)
	}
}

// TestHandleCronJobs_Create_LegacyToolInstanceIDsRefused: the removed field
// is an unknown field (400), not silently ignored.
func TestHandleCronJobs_Create_LegacyToolInstanceIDsRefused(t *testing.T) {
	h := newHandlerWithCronManager(&mockCronJobManager{})
	req := httptest.NewRequest(http.MethodPost, "/api/cron-jobs",
		strings.NewReader(`{"name":"Daily","schedule":"0 9 * * *","prompt":"Report","tool_instance_ids":[1]}`))
	w := httptest.NewRecorder()
	h.handleCronJobs(w, req)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "tool_instance_ids") {
		t.Fatalf("expected 400 naming tool_instance_ids, got %d: %s", w.Code, w.Body.String())
	}
}

// TestHandleCronJobs_Create_UnknownBuiltinIs400 maps the typed error.
func TestHandleCronJobs_Create_UnknownBuiltinIs400(t *testing.T) {
	mgr := &mockCronJobManager{createErr: fmt.Errorf("%w %q", services.ErrUnknownBuiltinTool, "ssh")}
	h := newHandlerWithCronManager(mgr)
	req := httptest.NewRequest(http.MethodPost, "/api/cron-jobs",
		strings.NewReader(`{"name":"Daily","schedule":"0 9 * * *","prompt":"Report","builtin_tools":["ssh"]}`))
	w := httptest.NewRecorder()
	h.handleCronJobs(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

// TestHandleCronJobByUUID_Update_ToolFields: present fields reach the
// patch; absent ones stay nil (untouched).
func TestHandleCronJobByUUID_Update_ToolFields(t *testing.T) {
	mgr := &mockCronJobManager{jobs: []database.CronJob{{UUID: "u1", Name: "Daily"}}}
	h := newHandlerWithCronManager(mgr)

	req := httptest.NewRequest(http.MethodPut, "/api/cron-jobs/u1",
		strings.NewReader(`{"tools_enabled":false,"builtin_tools":[]}`))
	w := httptest.NewRecorder()
	h.handleCronJobByUUID(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if mgr.lastPatch.ToolsEnabled == nil || *mgr.lastPatch.ToolsEnabled || mgr.lastPatch.BuiltinTools == nil || len(*mgr.lastPatch.BuiltinTools) != 0 {
		t.Fatalf("patch = %+v", mgr.lastPatch)
	}

	req = httptest.NewRequest(http.MethodPut, "/api/cron-jobs/u1", strings.NewReader(`{"schedule":"*/15 * * * *"}`))
	w = httptest.NewRecorder()
	h.handleCronJobByUUID(w, req)
	if mgr.lastPatch.ToolsEnabled != nil || mgr.lastPatch.BuiltinTools != nil {
		t.Errorf("absent tool fields must stay nil: %+v", mgr.lastPatch)
	}
}

// TestHandleCronJobByUUID_Delete_System rejects deletion of a system cron row
// with 409 so the UI can surface the constraint cleanly.
func TestHandleCronJobByUUID_Delete_System(t *testing.T) {
	mgr := &mockCronJobManager{
		jobs:      []database.CronJob{{UUID: "u1", Name: "memory-curator", IsSystem: true}},
		deleteErr: services.ErrSystemCronImmutable,
	}
	h := newHandlerWithCronManager(mgr)

	req := httptest.NewRequest(http.MethodDelete, "/api/cron-jobs/u1", nil)
	w := httptest.NewRecorder()
	h.handleCronJobByUUID(w, req)

	if w.Code != http.StatusConflict {
		t.Fatalf("expected 409 for system cron delete, got %d: %s", w.Code, w.Body.String())
	}
}

// TestHandleCronJobs_Create_RejectsLegacyModeAndDescription confirms the
// removal of mode/description was clean: out-of-date clients submitting
// either field land on a 400 from api.DecodeJSON (DisallowUnknownFields), so
// the operator hears about the broken request explicitly rather than having
// their stale field silently dropped. This guards against accidental
// re-introduction of those fields in CreateCronJobRequest.
func TestHandleCronJobs_Create_RejectsLegacyModeAndDescription(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{
			name: "legacy mode field",
			body: `{"name":"Legacy","schedule":"0 9 * * *","prompt":"p","mode":"oneshot"}`,
		},
		{
			name: "legacy description field",
			body: `{"name":"Legacy","schedule":"0 9 * * *","prompt":"p","description":"stale"}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mgr := &mockCronJobManager{}
			h := newHandlerWithCronManager(mgr)
			req := httptest.NewRequest(http.MethodPost, "/api/cron-jobs", bytes.NewReader([]byte(tc.body)))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			h.handleCronJobs(w, req)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
			}
			if mgr.lastCreated != nil {
				t.Errorf("create should not have fired on legacy field: %+v", mgr.lastCreated)
			}
		})
	}
}

// TestCronJobResponse_OmitsLegacyFields guards the response shape: even if
// a future regression accidentally re-adds mode/description JSON tags on the
// model, the API-facing cronJobResponse must never echo them.
func TestCronJobResponse_OmitsLegacyFields(t *testing.T) {
	mgr := &mockCronJobManager{jobs: []database.CronJob{{UUID: "u1", Name: "Daily"}}}
	h := newHandlerWithCronManager(mgr)

	req := httptest.NewRequest(http.MethodGet, "/api/cron-jobs/u1", nil)
	w := httptest.NewRecorder()
	h.handleCronJobByUUID(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	var generic map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &generic); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if _, ok := generic["mode"]; ok {
		t.Errorf("response should not include legacy mode field: %+v", generic)
	}
	if _, ok := generic["description"]; ok {
		t.Errorf("response should not include legacy description field: %+v", generic)
	}
}

// TestCronJobResponse_ExposesIsSystemAndToolFields verifies the response
// always carries is_system, tools_enabled and a builtin_tools array.
func TestCronJobResponse_ExposesIsSystemAndToolFields(t *testing.T) {
	mgr := &mockCronJobManager{jobs: []database.CronJob{{
		UUID:     "u1",
		Name:     "Dreaming",
		IsSystem: true,
	}}}
	h := newHandlerWithCronManager(mgr)

	req := httptest.NewRequest(http.MethodGet, "/api/cron-jobs/u1", nil)
	w := httptest.NewRecorder()
	h.handleCronJobByUUID(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	var generic map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &generic); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if generic["is_system"] != true || generic["tools_enabled"] != false {
		t.Errorf("flags wrong: %+v", generic)
	}
	if list, ok := generic["builtin_tools"].([]interface{}); !ok || len(list) != 0 {
		t.Errorf("builtin_tools must be an empty array, got %#v", generic["builtin_tools"])
	}
	if _, ok := generic["tools"]; ok {
		t.Errorf("legacy tools field must be gone: %+v", generic)
	}
}

// TestHandleCronJobs_ListMasksIntegrationCredentials asserts that
// /api/cron-jobs does not echo plaintext Slack tokens back to the client.
// The model layer eagerly preloads Channel.Integration via the runner, and
// Integration.Credentials is a JSONB blob — without explicit masking the
// bot_token / signing_secret / app_token would land on the wire.
func TestHandleCronJobs_ListMasksIntegrationCredentials(t *testing.T) {
	mgr := &mockCronJobManager{jobs: []database.CronJob{{
		UUID: "u1",
		Name: "Daily",
		Channel: &database.Channel{
			ID:            10,
			UUID:          "ch1",
			IntegrationID: 5,
			ExternalID:    "C12345",
			DisplayName:   "#alerts",
			Integration: database.Integration{
				ID:       5,
				UUID:     "intg-1",
				Provider: database.MessagingProviderSlack,
				Name:     "Slack",
				Credentials: database.JSONB{
					"bot_token":      "xoxb-secret-token",
					"signing_secret": "sssh",
					"app_token":      "xapp-token",
				},
			},
		},
	}}}
	h := newHandlerWithCronManager(mgr)

	req := httptest.NewRequest(http.MethodGet, "/api/cron-jobs", nil)
	w := httptest.NewRecorder()
	h.handleCronJobs(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	body := w.Body.String()
	for _, secret := range []string{"xoxb-secret-token", "sssh", "xapp-token"} {
		if strings.Contains(body, secret) {
			t.Errorf("response leaked secret %q: %s", secret, body)
		}
	}

	var got []cronJobResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(got) != 1 || got[0].Channel == nil || got[0].Channel.Integration == nil {
		t.Fatalf("expected one row with integration, got %+v", got)
	}
	maskedToken, _ := got[0].Channel.Integration.Credentials["bot_token"].(string)
	if maskedToken == "xoxb-secret-token" {
		t.Errorf("bot_token not masked: %q", maskedToken)
	}
}

func TestHandleCronJobs_Create_LLMConfig(t *testing.T) {
	for _, tc := range []struct {
		name, field string
		want        *uint
	}{
		{"absent", "", nil},
		{"null", `,"llm_config_id":null`, nil},
		{"set", `,"llm_config_id":7`, ptr(uint(7))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mgr := &mockCronJobManager{}
			h := newHandlerWithCronManager(mgr)
			body := `{"name":"X","schedule":"0 9 * * *","prompt":"p"` + tc.field + `}`
			w := httptest.NewRecorder()
			h.handleCronJobs(w, httptest.NewRequest(http.MethodPost, "/api/cron-jobs", strings.NewReader(body)))
			if w.Code != http.StatusCreated {
				t.Fatalf("expected 201, got %d: %s", w.Code, w.Body.String())
			}
			if !reflect.DeepEqual(mgr.lastLLMConfigID, tc.want) {
				t.Errorf("llm config id = %v, want %v", mgr.lastLLMConfigID, tc.want)
			}
		})
	}
}

// TestHandleCronJobByUUID_Update_LLMConfig pins the three cases of the field:
// absent keeps, null clears, a number sets.
func TestHandleCronJobByUUID_Update_LLMConfig(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		wantSet    bool
		wantValue  *uint
	}{
		{"absent keeps", `{"name":"X"}`, false, nil},
		{"null clears", `{"llm_config_id":null}`, true, nil},
		{"number sets", `{"llm_config_id":7}`, true, ptr(uint(7))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mgr := &mockCronJobManager{jobs: []database.CronJob{{UUID: "u1", Name: "Daily"}}}
			h := newHandlerWithCronManager(mgr)
			w := httptest.NewRecorder()
			h.handleCronJobByUUID(w, httptest.NewRequest(http.MethodPut, "/api/cron-jobs/u1", strings.NewReader(tc.body)))
			if w.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
			}
			got := mgr.lastPatch.LLMConfigID
			if got.Set != tc.wantSet || !reflect.DeepEqual(got.Value, tc.wantValue) {
				t.Errorf("patch = %+v, want set=%v value=%v", got, tc.wantSet, tc.wantValue)
			}
		})
	}
}

func TestHandleCronJobs_UnknownLLMConfigIs400(t *testing.T) {
	err := fmt.Errorf("%w: 999", services.ErrLLMConfigNotFound)
	mgr := &mockCronJobManager{createErr: err, updateErr: err}
	h := newHandlerWithCronManager(mgr)

	w := httptest.NewRecorder()
	h.handleCronJobs(w, httptest.NewRequest(http.MethodPost, "/api/cron-jobs",
		strings.NewReader(`{"name":"X","schedule":"0 9 * * *","prompt":"p","llm_config_id":999}`)))
	if w.Code != http.StatusBadRequest {
		t.Errorf("create: expected 400, got %d", w.Code)
	}
	w = httptest.NewRecorder()
	h.handleCronJobByUUID(w, httptest.NewRequest(http.MethodPut, "/api/cron-jobs/u1", strings.NewReader(`{"llm_config_id":999}`)))
	if w.Code != http.StatusBadRequest {
		t.Errorf("update: expected 400, got %d", w.Code)
	}
}

func TestCronJobResponse_LLMConfigHasNoSecrets(t *testing.T) {
	id := uint(7)
	mgr := &mockCronJobManager{jobs: []database.CronJob{
		{UUID: "u1", LLMSettingsID: &id, LLMSettings: &database.LLMSettings{
			ID: id, Name: "cheap", Provider: database.LLMProviderCustom, Model: "small-model",
			APIKey: "sk-secret", BaseURL: "https://llm.internal.example",
		}},
		{UUID: "u2"},
	}}
	w := httptest.NewRecorder()
	newHandlerWithCronManager(mgr).handleCronJobs(w, httptest.NewRequest(http.MethodGet, "/api/cron-jobs", nil))

	for _, leak := range []string{"api_key", "sk-secret", "base_url", "llm.internal.example"} {
		if strings.Contains(w.Body.String(), leak) {
			t.Errorf("response contains %q: %s", leak, w.Body.String())
		}
	}
	var got []map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"id": float64(7), "name": "cheap", "provider": "custom", "model": "small-model"}
	if got[0]["llm_config_id"] != float64(7) || !reflect.DeepEqual(got[0]["llm_config"], want) {
		t.Errorf("job with a config: %v / %v", got[0]["llm_config_id"], got[0]["llm_config"])
	}
	if v, ok := got[1]["llm_config_id"]; !ok || v != nil {
		t.Errorf("job without a config: llm_config_id = %v (present %v), want null", v, ok)
	}
}
