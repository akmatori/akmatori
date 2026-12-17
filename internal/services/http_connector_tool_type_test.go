package services

import (
	"strings"
	"testing"

	"github.com/akmatori/akmatori/internal/database"
	"gorm.io/gorm"
)

func findToolType(t *testing.T, db *gorm.DB, name string) *database.ToolType {
	t.Helper()
	var tt database.ToolType
	if err := db.Where("name = ?", name).First(&tt).Error; err != nil {
		return nil
	}
	return &tt
}

func TestHTTPConnector_CreateEnsuresToolType(t *testing.T) {
	db := setupHTTPConnectorTestDB(t)
	svc := &HTTPConnectorService{db: db}

	c := validHTTPConnector()
	c.AuthConfig = database.JSONB{"method": "api_key", "token_field": "api_key", "header_name": "X-Billing-Key"}
	if _, err := svc.CreateHTTPConnector(c); err != nil {
		t.Fatalf("create: %v", err)
	}

	tt := findToolType(t, db, "internal-billing")
	if tt == nil {
		t.Fatal("expected a tool type named after the connector")
	}
	if tt.Description != "Internal billing API" {
		t.Errorf("description = %q, want connector description", tt.Description)
	}
	props, _ := tt.Schema["properties"].(map[string]interface{})
	if _, ok := props["base_url"]; !ok {
		t.Errorf("schema missing base_url field: %#v", tt.Schema)
	}
	key, _ := props["api_key"].(map[string]interface{})
	if key["secret"] != true {
		t.Errorf("schema api_key must be secret: %#v", tt.Schema)
	}
	req, _ := tt.Schema["required"].([]interface{})
	if len(req) != 2 || req[0] != "base_url" || req[1] != "api_key" {
		t.Errorf("required = %#v, want [base_url api_key]", req)
	}

	// An instance of that type now resolves the way the gateway does
	// (JOIN tool_types ON name = connector.tool_type_name).
	inst := database.ToolInstance{ToolTypeID: tt.ID, Name: "Billing prod", LogicalName: "billing-prod", Enabled: true,
		Settings: database.JSONB{"base_url": "https://billing", "api_key": "k"}}
	if err := db.Create(&inst).Error; err != nil {
		t.Fatalf("create instance: %v", err)
	}
	var got database.ToolInstance
	err := db.Preload("ToolType").
		Joins("JOIN tool_types ON tool_types.id = tool_instances.tool_type_id").
		Where("tool_types.name = ? AND tool_instances.enabled = ?", c.ToolTypeName, true).
		First(&got).Error
	if err != nil || got.ID != inst.ID {
		t.Fatalf("gateway-style lookup failed: %v (got %+v)", err, got)
	}
}

func TestHTTPConnector_CreateAdoptsExistingToolType(t *testing.T) {
	db := setupHTTPConnectorTestDB(t)
	svc := &HTTPConnectorService{db: db}
	if err := db.Create(&database.ToolType{Name: "internal-billing", Description: "old"}).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}

	if _, err := svc.CreateHTTPConnector(validHTTPConnector()); err != nil {
		t.Fatalf("create: %v", err)
	}
	var count int64
	db.Model(&database.ToolType{}).Where("name = ?", "internal-billing").Count(&count)
	if count != 1 {
		t.Fatalf("tool types named internal-billing = %d, want 1", count)
	}
	if tt := findToolType(t, db, "internal-billing"); tt.Description != "Internal billing API" {
		t.Errorf("description = %q, want refreshed from connector", tt.Description)
	}
}

func TestHTTPConnector_RenameMovesToolTypeAndInstances(t *testing.T) {
	db := setupHTTPConnectorTestDB(t)
	svc := &HTTPConnectorService{db: db}
	c, err := svc.CreateHTTPConnector(validHTTPConnector())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	tt := findToolType(t, db, "internal-billing")
	inst := database.ToolInstance{ToolTypeID: tt.ID, Name: "Billing", LogicalName: "billing", Enabled: true}
	if err := db.Create(&inst).Error; err != nil {
		t.Fatalf("create instance: %v", err)
	}

	if _, err := svc.UpdateHTTPConnector(c.ID, map[string]interface{}{"tool_type_name": "billing-v2", "description": "Billing v2"}); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if findToolType(t, db, "internal-billing") != nil {
		t.Error("old tool type should be renamed away")
	}
	renamed := findToolType(t, db, "billing-v2")
	if renamed == nil || renamed.ID != tt.ID || renamed.Description != "Billing v2" {
		t.Fatalf("renamed tool type = %+v, want same row with new name/description", renamed)
	}
}

func TestHTTPConnector_DeleteRemovesUnusedToolTypeOnly(t *testing.T) {
	db := setupHTTPConnectorTestDB(t)
	svc := &HTTPConnectorService{db: db}

	unused, err := svc.CreateHTTPConnector(validHTTPConnector())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := svc.DeleteHTTPConnector(unused.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if findToolType(t, db, "internal-billing") != nil {
		t.Error("unused tool type must be deleted with its connector")
	}

	used := validHTTPConnector()
	used.ToolTypeName = "used-api"
	if _, err := svc.CreateHTTPConnector(used); err != nil {
		t.Fatalf("create: %v", err)
	}
	tt := findToolType(t, db, "used-api")
	if err := db.Create(&database.ToolInstance{ToolTypeID: tt.ID, Name: "Used", LogicalName: "used"}).Error; err != nil {
		t.Fatalf("create instance: %v", err)
	}
	if err := svc.DeleteHTTPConnector(used.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if findToolType(t, db, "used-api") == nil {
		t.Error("tool type with instances must be kept")
	}

	if err := svc.DeleteHTTPConnector(9999); err == nil {
		t.Error("deleting a missing connector must fail")
	}
}

func TestHTTPConnector_EnsureConnectorToolTypesBackfills(t *testing.T) {
	db := setupHTTPConnectorTestDB(t)
	svc := &HTTPConnectorService{db: db}
	// A connector row written before tool types were synced.
	c := validHTTPConnector()
	if err := db.Create(c).Error; err != nil {
		t.Fatalf("seed connector: %v", err)
	}
	if findToolType(t, db, c.ToolTypeName) != nil {
		t.Fatal("precondition: no tool type yet")
	}

	if err := svc.EnsureConnectorToolTypes(); err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if findToolType(t, db, c.ToolTypeName) == nil {
		t.Fatal("backfill must create the tool type")
	}
	// Idempotent.
	if err := svc.EnsureConnectorToolTypes(); err != nil {
		t.Fatalf("second backfill: %v", err)
	}
}

func TestHTTPConnector_RejectsBuiltInSeededNamespaces(t *testing.T) {
	db := setupHTTPConnectorTestDB(t)
	svc := &HTTPConnectorService{db: db}
	for _, name := range []string{"jira", "incidents", "proposals"} {
		c := validHTTPConnector()
		c.ToolTypeName = name
		if _, err := svc.CreateHTTPConnector(c); err == nil {
			t.Errorf("connector %q must be rejected as a built-in namespace", name)
		}
	}
}

func TestConnectorSettingsSchema_AuthMethods(t *testing.T) {
	tests := []struct {
		auth     database.JSONB
		wantKeys []string
	}{
		{nil, []string{"base_url"}},
		{database.JSONB{"method": "bearer_token"}, []string{"base_url", "token"}},
		{database.JSONB{"method": "basic_auth"}, []string{"base_url", "username", "password"}},
	}
	for _, tt := range tests {
		c := validHTTPConnector()
		c.AuthConfig = tt.auth
		props, _ := connectorSettingsSchema(c)["properties"].(map[string]interface{})
		if len(props) != len(tt.wantKeys) {
			t.Errorf("auth %v: properties = %v, want keys %v", tt.auth, props, tt.wantKeys)
		}
		for _, k := range tt.wantKeys {
			if _, ok := props[k]; !ok {
				t.Errorf("auth %v: missing property %q", tt.auth, k)
			}
		}
	}
}

// redactedSetting returns what the API shows for key of a stored instance.
func redactedSetting(t *testing.T, db *gorm.DB, instanceID uint, key string) interface{} {
	t.Helper()
	var got database.ToolInstance
	if err := db.Preload("ToolType").First(&got, instanceID).Error; err != nil {
		t.Fatalf("load instance: %v", err)
	}
	return database.RedactToolSettings(got.Settings, got.ToolType.Schema)[key]
}

func bearerAuth(field string) database.JSONB {
	return database.JSONB{"method": "bearer_token", "token_field": field}
}

// Tool settings are masked by the tool type's schema. A connector edit that
// declares a secret field public is accepted, and the field stays masked.
func TestHTTPConnector_SecretFieldStaysMasked(t *testing.T) {
	const secret = "stored-secret"
	tests := []struct {
		name      string
		tokenName string
		steps     []map[string]interface{}
	}{
		{"token field becomes the basic auth username", "username", []map[string]interface{}{
			{"auth_config": database.JSONB{"method": "basic_auth"}},
		}},
		{"token field becomes the base URL field", "old_token", []map[string]interface{}{
			{"auth_config": bearerAuth("new_token"), "base_url_field": "old_token"},
		}},
		{"field left behind by an earlier change", "old_token", []map[string]interface{}{
			{"auth_config": bearerAuth("new_token")},
			{"base_url_field": "old_token"},
		}},
		{"together with a rename", "old_token", []map[string]interface{}{
			{"tool_type_name": "billing-v2", "auth_config": bearerAuth("new_token"), "base_url_field": "old_token"},
		}},
		{"three edits in a row", "old_token", []map[string]interface{}{
			{"auth_config": bearerAuth("new_token")},
			{"base_url_field": "old_token"},
			{"auth_config": database.JSONB{"method": "basic_auth"}, "description": "changed"},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := setupHTTPConnectorTestDB(t)
			svc := &HTTPConnectorService{db: db}
			c := validHTTPConnector()
			c.AuthConfig = bearerAuth(tt.tokenName)
			if _, err := svc.CreateHTTPConnector(c); err != nil {
				t.Fatalf("create: %v", err)
			}
			toolType := findToolType(t, db, c.ToolTypeName)
			inst := database.ToolInstance{ToolTypeID: toolType.ID, Name: "Billing", LogicalName: "billing",
				Settings: database.JSONB{"base_url": "https://billing", tt.tokenName: secret}}
			if err := db.Create(&inst).Error; err != nil {
				t.Fatalf("create instance: %v", err)
			}

			for i, step := range tt.steps {
				if _, err := svc.UpdateHTTPConnector(c.ID, step); err != nil {
					t.Fatalf("step %d: %v", i, err)
				}
				if v := redactedSetting(t, db, inst.ID, tt.tokenName); v != database.ToolSecretMask {
					t.Fatalf("step %d: %s = %v, want the mask", i, tt.tokenName, v)
				}
			}

			// A masked round trip keeps the stored value.
			tools := &ToolService{db: db}
			settings := database.JSONB{"base_url": "https://billing", tt.tokenName: database.ToolSecretMask}
			if err := tools.UpdateToolInstance(inst.ID, ToolInstanceUpdate{Settings: &settings}); err != nil {
				t.Fatalf("update instance: %v", err)
			}
			got, err := tools.GetToolInstance(inst.ID)
			if err != nil {
				t.Fatalf("get: %v", err)
			}
			if got.Settings[tt.tokenName] != secret {
				t.Errorf("stored value = %v, want it kept", got.Settings[tt.tokenName])
			}
		})
	}
}

// A tool type kept for its instances is adopted by a new connector with the
// same name: the create path keeps its secret fields too.
func TestHTTPConnector_CreateKeepsSecretFields(t *testing.T) {
	db := setupHTTPConnectorTestDB(t)
	svc := &HTTPConnectorService{db: db}
	c := validHTTPConnector()
	c.AuthConfig = bearerAuth("username")
	if _, err := svc.CreateHTTPConnector(c); err != nil {
		t.Fatalf("create: %v", err)
	}
	inst := database.ToolInstance{ToolTypeID: findToolType(t, db, c.ToolTypeName).ID, Name: "Billing", LogicalName: "billing",
		Settings: database.JSONB{"username": "stored-secret"}}
	if err := db.Create(&inst).Error; err != nil {
		t.Fatalf("create instance: %v", err)
	}
	if err := svc.DeleteHTTPConnector(c.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}

	next := validHTTPConnector()
	next.AuthConfig = database.JSONB{"method": "basic_auth"}
	if _, err := svc.CreateHTTPConnector(next); err != nil {
		t.Fatalf("create: %v", err)
	}
	if v := redactedSetting(t, db, inst.ID, "username"); v != database.ToolSecretMask {
		t.Errorf("username = %v, want the mask", v)
	}
}

// A connector renamed onto a tool type kept for its instances (its connector
// was deleted) keeps the secret fields of both tool types, also when the
// source type has no instance and is dropped.
func TestHTTPConnector_RenameOntoKeptToolTypeKeepsSecretFields(t *testing.T) {
	db := setupHTTPConnectorTestDB(t)
	svc := &HTTPConnectorService{db: db}

	kept := validHTTPConnector()
	kept.ToolTypeName = "billing-v2"
	kept.AuthConfig = bearerAuth("kept_token")
	if _, err := svc.CreateHTTPConnector(kept); err != nil {
		t.Fatalf("create kept: %v", err)
	}
	inst := database.ToolInstance{ToolTypeID: findToolType(t, db, "billing-v2").ID, Name: "Billing", LogicalName: "billing",
		Settings: database.JSONB{"base_url": "https://billing", "kept_token": "tok-kept"}}
	if err := db.Create(&inst).Error; err != nil {
		t.Fatalf("create instance: %v", err)
	}
	if err := svc.DeleteHTTPConnector(kept.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}

	c := validHTTPConnector()
	c.AuthConfig = bearerAuth("old_token")
	if _, err := svc.CreateHTTPConnector(c); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := svc.UpdateHTTPConnector(c.ID, map[string]interface{}{
		"tool_type_name": "billing-v2", "auth_config": bearerAuth("new_token"), "base_url_field": "old_token",
	}); err != nil {
		t.Fatalf("rename: %v", err)
	}

	if findToolType(t, db, "internal-billing") != nil {
		t.Error("unused source tool type should be dropped")
	}
	got := database.ToolSchemaSecretFields(findToolType(t, db, "billing-v2").Schema)
	if strings.Join(got, ",") != "kept_token,old_token" {
		t.Errorf("secret_fields = %v, want both histories", got)
	}
	// A value written later into the field the source declared secret.
	if err := db.Model(&database.ToolInstance{}).Where("id = ?", inst.ID).
		Update("settings", database.JSONB{"old_token": "tok-old", "kept_token": "tok-kept"}).Error; err != nil {
		t.Fatalf("update instance: %v", err)
	}
	for _, key := range []string{"kept_token", "old_token"} {
		if v := redactedSetting(t, db, inst.ID, key); v != database.ToolSecretMask {
			t.Errorf("%s = %v, want the mask", key, v)
		}
	}
}

// A field the schema declares secret stays secret even if no instance holds
// a value in it at the time of the edit.
func TestHTTPConnector_SecretFieldStaysMaskedWithoutInstance(t *testing.T) {
	db := setupHTTPConnectorTestDB(t)
	svc := &HTTPConnectorService{db: db}
	c := validHTTPConnector()
	c.AuthConfig = bearerAuth("old_token")
	if _, err := svc.CreateHTTPConnector(c); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := svc.UpdateHTTPConnector(c.ID, map[string]interface{}{"auth_config": bearerAuth("new_token"), "base_url_field": "old_token"}); err != nil {
		t.Fatalf("update: %v", err)
	}
	inst := database.ToolInstance{ToolTypeID: findToolType(t, db, c.ToolTypeName).ID, Name: "Billing", LogicalName: "billing",
		Settings: database.JSONB{"old_token": "stored-secret"}}
	if err := db.Create(&inst).Error; err != nil {
		t.Fatalf("create instance: %v", err)
	}
	if v := redactedSetting(t, db, inst.ID, "old_token"); v != database.ToolSecretMask {
		t.Errorf("old_token = %v, want the mask", v)
	}
}

// Replay of overlapping writes in order: a save reads the instance, another
// client clears the field and the connector makes it public, then the first
// save writes the settings it read. The value comes back, but stays masked.
func TestHTTPConnector_StaleWriteStaysMasked(t *testing.T) {
	db := setupHTTPConnectorTestDB(t)
	svc := &HTTPConnectorService{db: db}
	tools := &ToolService{db: db}
	c := validHTTPConnector()
	c.AuthConfig = bearerAuth("old_token")
	if _, err := svc.CreateHTTPConnector(c); err != nil {
		t.Fatalf("create: %v", err)
	}
	inst, err := tools.CreateToolInstance(findToolType(t, db, c.ToolTypeName).ID, "Billing", "", database.JSONB{"base_url": "https://billing", "old_token": "stored-secret"})
	if err != nil {
		t.Fatalf("create instance: %v", err)
	}

	read, err := tools.GetToolInstance(inst.ID)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	cleared := database.JSONB{"base_url": "https://billing", "old_token": ""}
	if err := tools.UpdateToolInstance(inst.ID, ToolInstanceUpdate{Settings: &cleared}); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if _, err := svc.UpdateHTTPConnector(c.ID, map[string]interface{}{"auth_config": bearerAuth("new_token"), "base_url_field": "old_token"}); err != nil {
		t.Fatalf("make public: %v", err)
	}
	if err := db.Model(&database.ToolInstance{}).Where("id = ?", inst.ID).Update("settings", read.Settings).Error; err != nil {
		t.Fatalf("stale write: %v", err)
	}
	if v := redactedSetting(t, db, inst.ID, "old_token"); v != database.ToolSecretMask {
		t.Errorf("old_token = %v, want the mask", v)
	}
}

// A base URL field name that was never secret is public.
func TestHTTPConnector_NewPublicFieldStaysPublic(t *testing.T) {
	db := setupHTTPConnectorTestDB(t)
	svc := &HTTPConnectorService{db: db}
	c := validHTTPConnector()
	c.AuthConfig = bearerAuth("token")
	if _, err := svc.CreateHTTPConnector(c); err != nil {
		t.Fatalf("create: %v", err)
	}
	inst := database.ToolInstance{ToolTypeID: findToolType(t, db, c.ToolTypeName).ID, Name: "Billing", LogicalName: "billing",
		Settings: database.JSONB{"base_url": "https://billing", "token": "tok"}}
	if err := db.Create(&inst).Error; err != nil {
		t.Fatalf("create instance: %v", err)
	}
	if _, err := svc.UpdateHTTPConnector(c.ID, map[string]interface{}{"base_url_field": "api_url"}); err != nil {
		t.Fatalf("update: %v", err)
	}
	if err := db.Model(&database.ToolInstance{}).Where("id = ?", inst.ID).
		Update("settings", database.JSONB{"api_url": "https://billing", "token": "tok"}).Error; err != nil {
		t.Fatalf("update instance: %v", err)
	}
	if v := redactedSetting(t, db, inst.ID, "api_url"); v != "https://billing" {
		t.Errorf("api_url = %v, want it public", v)
	}
	if v := redactedSetting(t, db, inst.ID, "token"); v != database.ToolSecretMask {
		t.Errorf("token = %v, want the mask", v)
	}
}

// The startup backfill records secret fields of rows written before
// secret_fields existed, including a leftover auth field in an instance.
func TestEnsureConnectorToolTypes_RecordsSecretFields(t *testing.T) {
	db := setupHTTPConnectorTestDB(t)
	svc := &HTTPConnectorService{db: db}
	c := validHTTPConnector()
	c.AuthConfig = bearerAuth("new_token")
	if _, err := svc.CreateHTTPConnector(c); err != nil {
		t.Fatalf("create: %v", err)
	}
	toolType := findToolType(t, db, c.ToolTypeName)
	if err := db.Model(&database.ToolType{}).Where("id = ?", toolType.ID).Update("schema", connectorSettingsSchema(c)).Error; err != nil {
		t.Fatalf("reset schema: %v", err)
	}
	inst := database.ToolInstance{ToolTypeID: toolType.ID, Name: "Billing", LogicalName: "billing",
		Settings: database.JSONB{"base_url": "https://billing", "new_token": "tok-2", "old_token": "tok-1"}}
	if err := db.Create(&inst).Error; err != nil {
		t.Fatalf("create instance: %v", err)
	}

	if err := svc.EnsureConnectorToolTypes(); err != nil {
		t.Fatalf("backfill: %v", err)
	}
	got := database.ToolSchemaSecretFields(findToolType(t, db, c.ToolTypeName).Schema)
	if strings.Join(got, ",") != "new_token,old_token" {
		t.Errorf("secret_fields = %v", got)
	}
	if _, err := svc.UpdateHTTPConnector(c.ID, map[string]interface{}{"base_url_field": "old_token"}); err != nil {
		t.Fatalf("update: %v", err)
	}
	if v := redactedSetting(t, db, inst.ID, "old_token"); v != database.ToolSecretMask {
		t.Errorf("old_token = %v, want the mask", v)
	}
}

// A connector can name its token field ssh_keys. It is then a string secret
// like any other, not the key list of the SSH tool.
func TestHTTPConnector_SSHKeysAsTokenField(t *testing.T) {
	db := setupHTTPConnectorTestDB(t)
	svc := &HTTPConnectorService{db: db}
	tools := &ToolService{db: db}
	c := validHTTPConnector()
	c.AuthConfig = bearerAuth("ssh_keys")
	if _, err := svc.CreateHTTPConnector(c); err != nil {
		t.Fatalf("create: %v", err)
	}
	inst, err := tools.CreateToolInstance(findToolType(t, db, c.ToolTypeName).ID, "Billing", "", database.JSONB{"base_url": "https://billing", "ssh_keys": "tok-1"})
	if err != nil {
		t.Fatalf("create instance: %v", err)
	}

	// update sends value (nil = omit the field) and returns the stored row.
	update := func(value interface{}) *database.ToolInstance {
		t.Helper()
		settings := database.JSONB{"base_url": "https://billing"}
		if value != nil {
			settings["ssh_keys"] = value
		}
		if err := tools.UpdateToolInstance(inst.ID, ToolInstanceUpdate{Settings: &settings}); err != nil {
			t.Fatalf("update: %v", err)
		}
		got, err := tools.GetToolInstance(inst.ID)
		if err != nil {
			t.Fatalf("get: %v", err)
		}
		return got
	}

	got := update(database.ToolSecretMask)
	if got.Settings["ssh_keys"] != "tok-1" {
		t.Errorf("masked round trip stored %v", got.Settings["ssh_keys"])
	}
	if v := database.RedactToolSettings(got.Settings, got.ToolType.Schema)["ssh_keys"]; v != database.ToolSecretMask {
		t.Errorf("response value = %v, want the mask", v)
	}
	if got := update(nil); got.Settings["ssh_keys"] != "tok-1" {
		t.Errorf("omitted field stored %v", got.Settings["ssh_keys"])
	}
	if got := update("tok-2"); got.Settings["ssh_keys"] != "tok-2" {
		t.Errorf("rotation stored %v", got.Settings["ssh_keys"])
	}

	// The SSH key endpoints must not read or overwrite the token.
	if _, err := tools.AddSSHKey(inst.ID, "key", "PEM", true); err == nil || !strings.Contains(err.Error(), "validation failed") {
		t.Errorf("AddSSHKey err = %v, want a refusal", err)
	}
	if _, err := tools.GetSSHKeys(inst.ID); err == nil || !strings.Contains(err.Error(), "validation failed") {
		t.Errorf("GetSSHKeys err = %v, want a refusal", err)
	}
	name := "x"
	if _, err := tools.UpdateSSHKey(inst.ID, "id", &name, nil); err == nil || !strings.Contains(err.Error(), "validation failed") {
		t.Errorf("UpdateSSHKey err = %v, want a refusal", err)
	}
	if err := tools.DeleteSSHKey(inst.ID, "id"); err == nil || !strings.Contains(err.Error(), "validation failed") {
		t.Errorf("DeleteSSHKey err = %v, want a refusal", err)
	}

	// Declaring the field public is accepted; it stays masked and can be cleared.
	public := map[string]interface{}{"base_url_field": "ssh_keys", "auth_config": bearerAuth("token")}
	if _, err := svc.UpdateHTTPConnector(c.ID, public); err != nil {
		t.Fatalf("update connector: %v", err)
	}
	if v := redactedSetting(t, db, inst.ID, "ssh_keys"); v != database.ToolSecretMask {
		t.Errorf("ssh_keys = %v, want the mask", v)
	}
	if got := update(""); got.Settings["ssh_keys"] != "" {
		t.Errorf("clearing stored %v", got.Settings["ssh_keys"])
	}
}

// Replay of a startup backfill that overlaps a connector edit in another
// process: the backfill has read the connector and the tool type when the
// edit turns the public username field into the token field. The backfill
// must not write its older schema over that, so the token stays masked.
func TestEnsureConnectorToolTypes_ConcurrentEditStaysMasked(t *testing.T) {
	db := setupHTTPConnectorTestDB(t)
	svc := &HTTPConnectorService{db: db}
	c := validHTTPConnector()
	c.AuthConfig = database.JSONB{"method": "basic_auth"}
	if _, err := svc.CreateHTTPConnector(c); err != nil {
		t.Fatalf("create: %v", err)
	}
	inst := database.ToolInstance{ToolTypeID: findToolType(t, db, c.ToolTypeName).ID, Name: "Billing", LogicalName: "billing",
		Settings: database.JSONB{"base_url": "https://billing", "username": "tok"}}
	if err := db.Create(&inst).Error; err != nil {
		t.Fatalf("create instance: %v", err)
	}

	// The edit runs right after the backfill's first read of the tool type.
	armed := false
	var editErr error
	const hook = "test:concurrent_connector_edit"
	if err := db.Callback().Query().After("gorm:query").Register(hook, func(tx *gorm.DB) {
		if !armed || tx.Statement.Table != "tool_types" {
			return
		}
		armed = false
		_, editErr = svc.UpdateHTTPConnector(c.ID, map[string]interface{}{"auth_config": bearerAuth("username")})
	}); err != nil {
		t.Fatalf("register hook: %v", err)
	}

	armed = true
	if err := svc.EnsureConnectorToolTypes(); err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if armed || editErr != nil {
		t.Fatalf("concurrent edit did not run: armed=%v err=%v", armed, editErr)
	}

	if v := redactedSetting(t, db, inst.ID, "username"); v != database.ToolSecretMask {
		t.Errorf("username = %v, want the mask", v)
	}
	props, _ := findToolType(t, db, c.ToolTypeName).Schema["properties"].(map[string]interface{})
	if username, _ := props["username"].(map[string]interface{}); username["secret"] != true {
		t.Errorf("schema username = %#v, want the newer secret declaration", props["username"])
	}
}

// Replay of a startup backfill that overlaps a connector edit in another
// process: the edit commits after the backfill read the connector and before
// it reads the tool type. The backfill must not write the schema of the older
// connector, so the new base URL field stays public.
func TestEnsureConnectorToolTypes_EditBeforeToolTypeReadKeepsNewSchema(t *testing.T) {
	db := setupHTTPConnectorTestDB(t)
	svc := &HTTPConnectorService{db: db}
	c := validHTTPConnector()
	c.AuthConfig = bearerAuth("token")
	if _, err := svc.CreateHTTPConnector(c); err != nil {
		t.Fatalf("create: %v", err)
	}
	inst := database.ToolInstance{ToolTypeID: findToolType(t, db, c.ToolTypeName).ID, Name: "Billing", LogicalName: "billing",
		Settings: database.JSONB{"base_url": "https://billing", "token": "tok"}}
	if err := db.Create(&inst).Error; err != nil {
		t.Fatalf("create instance: %v", err)
	}

	// The edit runs right before the backfill's first read of the tool type.
	armed := false
	var editErr error
	const hook = "test:edit_before_tool_type_read"
	if err := db.Callback().Query().Before("gorm:query").Register(hook, func(tx *gorm.DB) {
		if !armed || tx.Statement.Table != "tool_types" {
			return
		}
		armed = false
		_, editErr = svc.UpdateHTTPConnector(c.ID, map[string]interface{}{"base_url_field": "api_url"})
	}); err != nil {
		t.Fatalf("register hook: %v", err)
	}

	armed = true
	if err := svc.EnsureConnectorToolTypes(); err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if armed || editErr != nil {
		t.Fatalf("concurrent edit did not run: armed=%v err=%v", armed, editErr)
	}

	props, _ := findToolType(t, db, c.ToolTypeName).Schema["properties"].(map[string]interface{})
	if _, ok := props["api_url"]; !ok {
		t.Errorf("schema properties = %v, want the edited base URL field api_url", props)
	}
	if err := db.Model(&database.ToolInstance{}).Where("id = ?", inst.ID).
		Update("settings", database.JSONB{"api_url": "https://billing", "token": "tok"}).Error; err != nil {
		t.Fatalf("update instance: %v", err)
	}
	if err := svc.EnsureConnectorToolTypes(); err != nil {
		t.Fatalf("second backfill: %v", err)
	}
	for _, name := range database.ToolSchemaSecretFields(findToolType(t, db, c.ToolTypeName).Schema) {
		if name == "api_url" {
			t.Error("api_url recorded in secret_fields, want it public")
		}
	}
	if v := redactedSetting(t, db, inst.ID, "api_url"); v != "https://billing" {
		t.Errorf("api_url = %v, want it public", v)
	}
}

// Replay of two overlapping connector updates without instances: both read
// the connector under its first name, the first renames it, then the second
// renames it again. The second must move the tool type from the name the
// connector has now, so both destinations keep the recorded secret fields.
func TestHTTPConnector_ConcurrentRenamesKeepSecretFields(t *testing.T) {
	db := setupHTTPConnectorTestDB(t)
	svc := &HTTPConnectorService{db: db}
	c := validHTTPConnector()
	c.AuthConfig = bearerAuth("old_token")
	if _, err := svc.CreateHTTPConnector(c); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := svc.UpdateHTTPConnector(c.ID, map[string]interface{}{"auth_config": bearerAuth("new_token")}); err != nil {
		t.Fatalf("change token field: %v", err)
	}

	// The first rename runs right after the second update read the connector.
	armed := false
	var firstErr error
	var firstSecrets []string
	const hook = "test:concurrent_connector_rename"
	if err := db.Callback().Query().After("gorm:query").Register(hook, func(tx *gorm.DB) {
		if !armed || tx.Statement.Table != "http_connectors" {
			return
		}
		armed = false
		if _, firstErr = svc.UpdateHTTPConnector(c.ID, map[string]interface{}{"tool_type_name": "billing-b"}); firstErr != nil {
			return
		}
		if tt := findToolType(t, db, "billing-b"); tt != nil {
			firstSecrets = database.ToolSchemaSecretFields(tt.Schema)
		}
	}); err != nil {
		t.Fatalf("register hook: %v", err)
	}

	armed = true
	got, err := svc.UpdateHTTPConnector(c.ID, map[string]interface{}{"tool_type_name": "billing-c", "base_url_field": "old_token"})
	if err != nil {
		t.Fatalf("second rename: %v", err)
	}
	if armed || firstErr != nil {
		t.Fatalf("first rename did not run: armed=%v err=%v", armed, firstErr)
	}
	if got.ToolTypeName != "billing-c" {
		t.Errorf("connector name = %q, want billing-c", got.ToolTypeName)
	}
	if strings.Join(firstSecrets, ",") != "new_token,old_token" {
		t.Errorf("first destination secret_fields = %v", firstSecrets)
	}
	for _, name := range []string{c.ToolTypeName, "billing-b"} {
		if findToolType(t, db, name) != nil {
			t.Errorf("tool type %q left behind", name)
		}
	}
	final := findToolType(t, db, "billing-c")
	if final == nil {
		t.Fatal("tool type billing-c missing")
	}
	if secrets := database.ToolSchemaSecretFields(final.Schema); strings.Join(secrets, ",") != "new_token,old_token" {
		t.Errorf("second destination secret_fields = %v", secrets)
	}
	inst := database.ToolInstance{ToolTypeID: final.ID, Name: "Billing", LogicalName: "billing",
		Settings: database.JSONB{"old_token": "https://billing", "new_token": "tok"}}
	if err := db.Create(&inst).Error; err != nil {
		t.Fatalf("create instance: %v", err)
	}
	if v := redactedSetting(t, db, inst.ID, "old_token"); v != database.ToolSecretMask {
		t.Errorf("old_token = %v, want the mask", v)
	}
}
