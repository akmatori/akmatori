package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/akmatori/akmatori/internal/database"
	"github.com/akmatori/akmatori/internal/services"
	"github.com/akmatori/akmatori/internal/testhelpers"
)

const testConnectorToken = "conn-real-secret-token"

// An HTTP connector tool type marks its own auth fields secret in the stored
// schema (for example a custom token field). The tools API must mask them
// like built-in secrets and keep them on a masked round trip.
func TestToolResponses_MaskConnectorSchemaSecrets(t *testing.T) {
	db := testhelpers.NewGlobalSQLiteDB(t, &database.ToolType{}, &database.ToolInstance{}, &database.Skill{})
	tt := database.ToolType{Name: "cve_watch", Schema: database.JSONB{
		"type": "object",
		"properties": map[string]interface{}{
			"base_url":   map[string]interface{}{"type": "string"},
			"auth_token": map[string]interface{}{"type": "string", "secret": true},
		},
	}}
	if err := db.Create(&tt).Error; err != nil {
		t.Fatalf("create tool type: %v", err)
	}
	tool := testhelpers.NewToolInstanceBuilder().
		WithToolTypeID(tt.ID).WithName("CVE feed").WithLogicalName("cve-feed").
		WithSettings(database.JSONB{"base_url": "https://cve.example.com", "auth_token": testConnectorToken}).Build()
	if err := db.Create(&tool).Error; err != nil {
		t.Fatalf("create tool instance: %v", err)
	}
	h := NewAPIHandler(promptOnlySkillService{}, services.NewToolService(), nil, nil, nil, nil, nil, nil, nil, nil, nil)

	do := func(method, path, body string, call func(*APIHandler, http.ResponseWriter, *http.Request), want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		call(h, w, httptest.NewRequest(method, path, bytes.NewBufferString(body)))
		if w.Code != want {
			t.Fatalf("%s %s = %d, want %d; body=%s", method, path, w.Code, want, w.Body.String())
		}
		if strings.Contains(w.Body.String(), testConnectorToken) {
			t.Fatalf("%s %s leaks the connector token: %s", method, path, w.Body.String())
		}
		return w.Body.String()
	}

	byID := fmt.Sprintf("/api/tools/%d", tool.ID)
	do(http.MethodGet, "/api/tools", "", (*APIHandler).handleTools, http.StatusOK)
	body := do(http.MethodGet, byID, "", (*APIHandler).handleToolByID, http.StatusOK)
	var got database.ToolInstance
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Settings["auth_token"] != database.ToolSecretMask || got.Settings["base_url"] != "https://cve.example.com" {
		t.Errorf("settings = %v, want masked token and the public base_url", got.Settings)
	}

	// Create: the response keeps its settings (masked), and a mask copied
	// from a response is not stored as the credential.
	body = do(http.MethodPost, "/api/tools", fmt.Sprintf(`{"tool_type_id":%d,"name":"CVE feed 2","settings":{"base_url":"https://b.example.com","auth_token":%q}}`, tt.ID, testConnectorToken), (*APIHandler).handleTools, http.StatusCreated)
	var created database.ToolInstance
	if err := json.Unmarshal([]byte(body), &created); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	if created.Settings["auth_token"] != database.ToolSecretMask || created.Settings["base_url"] != "https://b.example.com" {
		t.Errorf("create response settings = %v", created.Settings)
	}
	body = do(http.MethodPost, "/api/tools", fmt.Sprintf(`{"tool_type_id":%d,"name":"CVE feed 3","settings":{"base_url":"https://c.example.com","auth_token":%q}}`, tt.ID, database.ToolSecretMask), (*APIHandler).handleTools, http.StatusCreated)
	if err := json.Unmarshal([]byte(body), &created); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	if copied, err := services.NewToolService().GetToolInstance(created.ID); err != nil || copied.Settings["auth_token"] != nil {
		t.Errorf("a copied mask was stored: %v (err %v)", copied, err)
	}

	// The UI sends back what it read: the mask must keep the stored token.
	do(http.MethodPut, byID, fmt.Sprintf(`{"settings":{"base_url":"https://cve2.example.com","auth_token":%q}}`, database.ToolSecretMask), (*APIHandler).handleToolByID, http.StatusOK)
	stored, err := services.NewToolService().GetToolInstance(tool.ID)
	if err != nil {
		t.Fatalf("GetToolInstance: %v", err)
	}
	if stored.Settings["auth_token"] != testConnectorToken || stored.Settings["base_url"] != "https://cve2.example.com" {
		t.Errorf("masked round trip: %v", stored.Settings)
	}
}

// Without the tool type the secret fields are unknown: send no settings.
func TestRedactToolInstance_FailsClosedWithoutToolType(t *testing.T) {
	ti := &database.ToolInstance{Settings: database.JSONB{"auth_token": "x"}}
	redactToolInstance(ti)
	if ti.Settings != nil {
		t.Errorf("settings = %v, want nil", ti.Settings)
	}
}

// A connector instance can hold a list under a field the schema declares
// public (such as an old SSH key list under ssh_keys). It is masked as a
// whole in every response and kept by a masked update.
func TestToolResponses_MaskListUnderPublicConnectorField(t *testing.T) {
	const pem = "-----BEGIN OPENSSH PRIVATE KEY-----legacy"
	db := testhelpers.NewGlobalSQLiteDB(t, &database.ToolType{}, &database.ToolInstance{}, &database.Skill{})
	tt := database.ToolType{Name: "legacy_api", Schema: database.JSONB{
		"type": "object",
		"properties": map[string]interface{}{
			"ssh_keys": map[string]interface{}{"type": "string", "format": "uri"},
		},
	}}
	if err := db.Create(&tt).Error; err != nil {
		t.Fatalf("create tool type: %v", err)
	}
	tool := testhelpers.NewToolInstanceBuilder().
		WithToolTypeID(tt.ID).WithName("Legacy").WithLogicalName("legacy").
		WithSettings(database.JSONB{"ssh_keys": []interface{}{map[string]interface{}{"id": "k1", "name": "old", "private_key": pem}}}).Build()
	if err := db.Create(&tool).Error; err != nil {
		t.Fatalf("create tool instance: %v", err)
	}
	h := NewAPIHandler(promptOnlySkillService{}, services.NewToolService(), nil, nil, nil, nil, nil, nil, nil, nil, nil)

	do := func(method, path, body string, call func(*APIHandler, http.ResponseWriter, *http.Request), want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		call(h, w, httptest.NewRequest(method, path, bytes.NewBufferString(body)))
		if w.Code != want {
			t.Fatalf("%s %s = %d, want %d; body=%s", method, path, w.Code, want, w.Body.String())
		}
		if strings.Contains(w.Body.String(), pem) || strings.Contains(w.Body.String(), `"k1"`) {
			t.Fatalf("%s %s shows the stored list: %s", method, path, w.Body.String())
		}
		return w.Body.String()
	}

	byID := fmt.Sprintf("/api/tools/%d", tool.ID)
	do(http.MethodGet, "/api/tools", "", (*APIHandler).handleTools, http.StatusOK)
	for _, body := range []string{
		do(http.MethodGet, byID, "", (*APIHandler).handleToolByID, http.StatusOK),
		do(http.MethodPut, byID, fmt.Sprintf(`{"settings":{"ssh_keys":%q}}`, database.ToolSecretMask), (*APIHandler).handleToolByID, http.StatusOK),
	} {
		var got database.ToolInstance
		if err := json.Unmarshal([]byte(body), &got); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if got.Settings["ssh_keys"] != database.ToolSecretMask {
			t.Errorf("ssh_keys = %v, want the mask", got.Settings["ssh_keys"])
		}
	}
	stored, err := services.NewToolService().GetToolInstance(tool.ID)
	if err != nil {
		t.Fatalf("GetToolInstance: %v", err)
	}
	if _, ok := stored.Settings["ssh_keys"].([]interface{}); !ok {
		t.Errorf("masked update did not keep the list: %v", stored.Settings["ssh_keys"])
	}
	do(http.MethodGet, byID+"/ssh-keys", "", func(h *APIHandler, w http.ResponseWriter, r *http.Request) {
		h.handleSSHKeys(w, r, tool.ID)
	}, http.StatusBadRequest)
}
