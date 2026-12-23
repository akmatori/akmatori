package database

import (
	"context"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func setupLLMTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("failed to open test database: %v", err)
	}
	if err := db.AutoMigrate(&LLMSettings{}); err != nil {
		t.Fatalf("failed to migrate: %v", err)
	}
	// Point global DB to test DB
	DB = db
	return db
}

func TestCreateLLMSettings(t *testing.T) {
	setupLLMTestDB(t)

	settings := &LLMSettings{
		Name:          "My OpenAI",
		Provider:      LLMProviderOpenAI,
		APIKey:        "sk-test",
		Model:         "gpt-4",
		ThinkingLevel: ThinkingLevelMedium,
	}
	err := CreateLLMSettings(settings)
	if err != nil {
		t.Fatalf("CreateLLMSettings failed: %v", err)
	}
	if settings.ID == 0 {
		t.Error("expected ID to be set after create")
	}
}

func TestCreateLLMSettings_NameUniqueness(t *testing.T) {
	setupLLMTestDB(t)

	s1 := &LLMSettings{Name: "Production", Provider: LLMProviderOpenAI, Model: "gpt-4"}
	if err := CreateLLMSettings(s1); err != nil {
		t.Fatalf("first create failed: %v", err)
	}

	// Same name, different provider should fail
	s2 := &LLMSettings{Name: "Production", Provider: LLMProviderAnthropic, Model: "claude-sonnet-4-6"}
	err := CreateLLMSettings(s2)
	if err == nil {
		t.Error("expected error for duplicate name, got nil")
	}
}

func TestCreateLLMSettings_SameProviderDifferentNames(t *testing.T) {
	setupLLMTestDB(t)

	s1 := &LLMSettings{Name: "OpenAI Prod", Provider: LLMProviderOpenAI, Model: "gpt-4"}
	if err := CreateLLMSettings(s1); err != nil {
		t.Fatalf("first create failed: %v", err)
	}

	s2 := &LLMSettings{Name: "OpenAI Dev", Provider: LLMProviderOpenAI, Model: "gpt-3.5-turbo"}
	if err := CreateLLMSettings(s2); err != nil {
		t.Fatalf("second create with same provider but different name should succeed: %v", err)
	}
}

func TestGetLLMSettingsByID(t *testing.T) {
	setupLLMTestDB(t)

	created := &LLMSettings{Name: "Test Config", Provider: LLMProviderAnthropic, Model: "claude-sonnet-4-6"}
	if err := CreateLLMSettings(created); err != nil {
		t.Fatalf("create failed: %v", err)
	}

	found, err := GetLLMSettingsByID(created.ID)
	if err != nil {
		t.Fatalf("GetLLMSettingsByID failed: %v", err)
	}
	if found.Name != "Test Config" {
		t.Errorf("expected name 'Test Config', got %q", found.Name)
	}
	if found.Provider != LLMProviderAnthropic {
		t.Errorf("expected provider anthropic, got %s", found.Provider)
	}
}

func TestGetLLMSettingsByID_NotFound(t *testing.T) {
	setupLLMTestDB(t)

	_, err := GetLLMSettingsByID(999)
	if err == nil {
		t.Error("expected error for non-existent ID, got nil")
	}
}

func TestSetActiveLLMConfig(t *testing.T) {
	setupLLMTestDB(t)

	s1 := &LLMSettings{Name: "Config A", Provider: LLMProviderOpenAI, APIKey: "sk-key-a", Active: true}
	s2 := &LLMSettings{Name: "Config B", Provider: LLMProviderAnthropic, APIKey: "sk-key-b", Active: false}
	if err := CreateLLMSettings(s1); err != nil {
		t.Fatalf("create s1: %v", err)
	}
	if err := CreateLLMSettings(s2); err != nil {
		t.Fatalf("create s2: %v", err)
	}

	// Switch active to Config B
	if err := SetActiveLLMConfig(s2.ID); err != nil {
		t.Fatalf("SetActiveLLMConfig failed: %v", err)
	}

	// Verify Config A is no longer active
	a, _ := GetLLMSettingsByID(s1.ID)
	if a.Active {
		t.Error("expected Config A to be inactive")
	}

	// Verify Config B is active
	b, _ := GetLLMSettingsByID(s2.ID)
	if !b.Active {
		t.Error("expected Config B to be active")
	}

	// Verify GetLLMSettings returns the active one
	active, err := GetLLMSettings()
	if err != nil {
		t.Fatalf("GetLLMSettings failed: %v", err)
	}
	if active.ID != s2.ID {
		t.Errorf("expected active config ID %d, got %d", s2.ID, active.ID)
	}
}

func TestSetActiveLLMConfig_NotFound(t *testing.T) {
	setupLLMTestDB(t)

	err := SetActiveLLMConfig(999)
	if err == nil {
		t.Error("expected error for non-existent ID, got nil")
	}
}

func TestSetActiveLLMConfig_NoAPIKeyRejected(t *testing.T) {
	setupLLMTestDB(t)

	s1 := &LLMSettings{Name: "With Key", Provider: LLMProviderOpenAI, APIKey: "sk-key", Active: true}
	s2 := &LLMSettings{Name: "No Key", Provider: LLMProviderAnthropic, Active: false}
	if err := CreateLLMSettings(s1); err != nil {
		t.Fatalf("create s1: %v", err)
	}
	if err := CreateLLMSettings(s2); err != nil {
		t.Fatalf("create s2: %v", err)
	}

	err := SetActiveLLMConfig(s2.ID)
	if err == nil {
		t.Error("expected error when activating config without API key, got nil")
	}
	if err != nil && !strings.Contains(err.Error(), "API key") {
		t.Errorf("expected 'API key' in error message, got: %v", err)
	}
}

func TestSetActiveLLMConfig_EnablesDisabledConfig(t *testing.T) {
	setupLLMTestDB(t)

	s1 := &LLMSettings{Name: "Active", Provider: LLMProviderOpenAI, APIKey: "sk-key-a", Active: true, Enabled: true}
	s2 := &LLMSettings{Name: "Disabled", Provider: LLMProviderAnthropic, APIKey: "sk-key-b", Active: false, Enabled: false}
	if err := CreateLLMSettings(s1); err != nil {
		t.Fatalf("create s1: %v", err)
	}
	if err := CreateLLMSettings(s2); err != nil {
		t.Fatalf("create s2: %v", err)
	}

	// Activating a disabled config should succeed and set enabled=true
	if err := SetActiveLLMConfig(s2.ID); err != nil {
		t.Fatalf("SetActiveLLMConfig failed: %v", err)
	}

	b, _ := GetLLMSettingsByID(s2.ID)
	if !b.Active {
		t.Error("expected Config B to be active")
	}
	if !b.Enabled {
		t.Error("expected Config B to be enabled after activation")
	}
	if !b.IsActive() {
		t.Error("expected Config B to pass IsActive() check after activation")
	}
}

func TestDeleteLLMSettings(t *testing.T) {
	setupLLMTestDB(t)

	s1 := &LLMSettings{Name: "Active", Provider: LLMProviderOpenAI, Active: true}
	s2 := &LLMSettings{Name: "Inactive", Provider: LLMProviderAnthropic, Active: false}
	if err := CreateLLMSettings(s1); err != nil {
		t.Fatalf("create s1: %v", err)
	}
	if err := CreateLLMSettings(s2); err != nil {
		t.Fatalf("create s2: %v", err)
	}

	// Deleting inactive config should succeed
	if err := DeleteLLMSettings(s2.ID); err != nil {
		t.Fatalf("DeleteLLMSettings failed: %v", err)
	}

	// Verify it's gone
	_, err := GetLLMSettingsByID(s2.ID)
	if err == nil {
		t.Error("expected error after delete, got nil")
	}
}

func TestDeleteLLMSettings_ActiveConfigRejected(t *testing.T) {
	setupLLMTestDB(t)

	s := &LLMSettings{Name: "Active One", Provider: LLMProviderOpenAI, Active: true}
	if err := CreateLLMSettings(s); err != nil {
		t.Fatalf("create: %v", err)
	}

	err := DeleteLLMSettings(s.ID)
	if err == nil {
		t.Error("expected error when deleting active config, got nil")
	}
}

func TestDeleteLLMSettings_NotFound(t *testing.T) {
	setupLLMTestDB(t)

	err := DeleteLLMSettings(999)
	if err == nil {
		t.Error("expected error for non-existent ID, got nil")
	}
}

func TestDeleteLLMSettings_LastConfigRejected(t *testing.T) {
	setupLLMTestDB(t)

	s := &LLMSettings{Name: "Only Config", Provider: LLMProviderOpenAI, Active: false}
	if err := CreateLLMSettings(s); err != nil {
		t.Fatalf("create: %v", err)
	}

	err := DeleteLLMSettings(s.ID)
	if err == nil {
		t.Error("expected error when deleting last config, got nil")
	}
	if err != nil && !strings.Contains(err.Error(), "last") {
		t.Errorf("expected 'last' in error message, got: %v", err)
	}
}

func TestGetAllLLMSettings_OrderByProviderThenName(t *testing.T) {
	setupLLMTestDB(t)

	configs := []*LLMSettings{
		{Name: "OpenAI Beta", Provider: LLMProviderOpenAI},
		{Name: "Anthropic", Provider: LLMProviderAnthropic},
		{Name: "OpenAI Alpha", Provider: LLMProviderOpenAI},
	}
	for _, c := range configs {
		if err := CreateLLMSettings(c); err != nil {
			t.Fatalf("create failed: %v", err)
		}
	}

	all, err := GetAllLLMSettings()
	if err != nil {
		t.Fatalf("GetAllLLMSettings failed: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("expected 3 configs, got %d", len(all))
	}

	// anthropic comes before openai alphabetically
	if all[0].Provider != LLMProviderAnthropic {
		t.Errorf("expected first config to be anthropic, got %s", all[0].Provider)
	}
	// OpenAI Alpha before OpenAI Beta
	if all[1].Name != "OpenAI Alpha" {
		t.Errorf("expected second config name 'OpenAI Alpha', got %q", all[1].Name)
	}
	if all[2].Name != "OpenAI Beta" {
		t.Errorf("expected third config name 'OpenAI Beta', got %q", all[2].Name)
	}
}

func TestMigrateLLMSettingsName(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("failed to open test database: %v", err)
	}
	// Create table WITHOUT unique index on name to simulate pre-migration state
	// (pre-migration rows can have duplicate empty names)
	db.Exec(`CREATE TABLE llm_settings (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name VARCHAR(100) NOT NULL DEFAULT '',
		provider VARCHAR(50) NOT NULL,
		api_key TEXT,
		model VARCHAR(100),
		thinking_level VARCHAR(50) DEFAULT 'medium',
		base_url TEXT,
		enabled BOOLEAN DEFAULT 0,
		active BOOLEAN DEFAULT 0,
		created_at DATETIME,
		updated_at DATETIME
	)`)

	// Insert rows with empty names (simulating pre-migration state)
	db.Exec("INSERT INTO llm_settings (name, provider, model, thinking_level, active) VALUES ('', 'openai', 'gpt-4', 'medium', 1)")
	db.Exec("INSERT INTO llm_settings (name, provider, model, thinking_level, active) VALUES ('', 'anthropic', 'claude-sonnet-4-6', 'medium', 0)")
	// One row that already has a name - should not be touched
	db.Exec("INSERT INTO llm_settings (name, provider, model, thinking_level, active) VALUES ('My Custom', 'custom', '', 'medium', 0)")

	if err := migrateLLMSettingsName(db); err != nil {
		t.Fatalf("migrateLLMSettingsName failed: %v", err)
	}

	var rows []LLMSettings
	db.Order("id asc").Find(&rows)

	if len(rows) != 3 {
		t.Fatalf("expected 3 rows, got %d", len(rows))
	}
	if rows[0].Name != "OpenAI" {
		t.Errorf("expected first row name 'OpenAI', got %q", rows[0].Name)
	}
	if rows[1].Name != "Anthropic" {
		t.Errorf("expected second row name 'Anthropic', got %q", rows[1].Name)
	}
	if rows[2].Name != "My Custom" {
		t.Errorf("expected third row name unchanged 'My Custom', got %q", rows[2].Name)
	}
}

func TestMigrateLLMSettingsName_DuplicateProviders(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("failed to open test database: %v", err)
	}
	db.Exec(`CREATE TABLE llm_settings (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name VARCHAR(100) NOT NULL DEFAULT '',
		provider VARCHAR(50) NOT NULL,
		api_key TEXT,
		model VARCHAR(100),
		thinking_level VARCHAR(50) DEFAULT 'medium',
		base_url TEXT,
		enabled BOOLEAN DEFAULT 0,
		active BOOLEAN DEFAULT 0,
		created_at DATETIME,
		updated_at DATETIME
	)`)

	// Two rows with the same provider and empty names
	db.Exec("INSERT INTO llm_settings (name, provider, model, thinking_level, active) VALUES ('', 'openai', 'gpt-4', 'medium', 1)")
	db.Exec("INSERT INTO llm_settings (name, provider, model, thinking_level, active) VALUES ('', 'openai', 'gpt-3.5', 'medium', 0)")
	db.Exec("INSERT INTO llm_settings (name, provider, model, thinking_level, active) VALUES ('', 'anthropic', 'claude-sonnet-4-6', 'medium', 0)")

	if err := migrateLLMSettingsName(db); err != nil {
		t.Fatalf("migrateLLMSettingsName failed: %v", err)
	}

	var rows []LLMSettings
	db.Order("id asc").Find(&rows)

	if len(rows) != 3 {
		t.Fatalf("expected 3 rows, got %d", len(rows))
	}
	if rows[0].Name != "OpenAI" {
		t.Errorf("expected first row name 'OpenAI', got %q", rows[0].Name)
	}
	if rows[1].Name != "OpenAI (2)" {
		t.Errorf("expected second row name 'OpenAI (2)', got %q", rows[1].Name)
	}
	if rows[2].Name != "Anthropic" {
		t.Errorf("expected third row name 'Anthropic', got %q", rows[2].Name)
	}

	// Verify all names are unique
	names := make(map[string]bool)
	for _, r := range rows {
		if names[r.Name] {
			t.Errorf("duplicate name: %q", r.Name)
		}
		names[r.Name] = true
	}
}

func TestMigrateLLMSettingsName_NoRowsToMigrate(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("failed to open test database: %v", err)
	}
	if err := db.AutoMigrate(&LLMSettings{}); err != nil {
		t.Fatalf("failed to migrate: %v", err)
	}

	// No rows with empty names - should be a no-op
	db.Exec("INSERT INTO llm_settings (name, provider, model, thinking_level, active) VALUES ('Existing', 'openai', 'gpt-4', 'medium', 1)")

	if err := migrateLLMSettingsName(db); err != nil {
		t.Fatalf("migrateLLMSettingsName failed: %v", err)
	}

	var row LLMSettings
	db.First(&row)
	if row.Name != "Existing" {
		t.Errorf("expected name 'Existing', got %q", row.Name)
	}
}

func TestSeedLLMProviders_SetsNames(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("failed to open test database: %v", err)
	}
	if err := db.AutoMigrate(&LLMSettings{}); err != nil {
		t.Fatalf("failed to migrate: %v", err)
	}
	DB = db

	if err := seedLLMProviders(); err != nil {
		t.Fatalf("seedLLMProviders failed: %v", err)
	}

	var rows []LLMSettings
	db.Order("provider asc").Find(&rows)

	if len(rows) != 5 {
		t.Fatalf("expected 5 rows, got %d", len(rows))
	}

	// Verify each row has a non-empty name matching its provider display name
	for _, row := range rows {
		expected := ProviderDisplayName(row.Provider)
		if row.Name != expected {
			t.Errorf("provider %s: expected name %q, got %q", row.Provider, expected, row.Name)
		}
	}
}

// TestSeedLLMProviders_ModelsMatchUIRecommended locks the seeded model values to the
// UI's "(Recommended)" entries in web/src/components/settings/LLMSettingsSection.tsx.
// If the UI changes, update both sides together.
func TestSeedLLMProviders_ModelsMatchUIRecommended(t *testing.T) {
	expected := map[LLMProvider]string{
		LLMProviderOpenAI:     "gpt-5.5",
		LLMProviderAnthropic:  "claude-sonnet-4-6",
		LLMProviderGoogle:     "gemini-3.1-pro-preview",
		LLMProviderOpenRouter: "openai/gpt-5.5",
		LLMProviderCustom:     "",
	}
	if len(defaultModelsPerProvider) != len(expected) {
		t.Errorf("defaultModelsPerProvider has %d entries, want %d", len(defaultModelsPerProvider), len(expected))
	}
	for p, want := range expected {
		if got := defaultModelsPerProvider[p]; got != want {
			t.Errorf("provider %s: expected default model %q, got %q", p, want, got)
		}
	}
}

func TestMigrateOpenRouterDashFormModels(t *testing.T) {
	db := setupLLMTestDB(t)

	// Stale dash-form OpenRouter rows seeded by older Akmatori releases.
	staleSonnet46 := &LLMSettings{Name: "Stale 4-6", Provider: LLMProviderOpenRouter, Model: "anthropic/claude-sonnet-4-6"}
	staleSonnet45 := &LLMSettings{Name: "Stale 4-5", Provider: LLMProviderOpenRouter, Model: "anthropic/claude-sonnet-4-5"}
	// Untouched: OpenRouter row already on a registered alias.
	freshSonnet46 := &LLMSettings{Name: "Fresh", Provider: LLMProviderOpenRouter, Model: "anthropic/claude-sonnet-4.6"}
	// Untouched: dash-form on a non-OpenRouter provider (Anthropic native uses dash-form).
	anthropicNative := &LLMSettings{Name: "Anthropic", Provider: LLMProviderAnthropic, Model: "claude-sonnet-4-6"}
	// Untouched: OpenRouter row on a model not in the rename list.
	customRow := &LLMSettings{Name: "Custom", Provider: LLMProviderOpenRouter, Model: "openai/gpt-5.5"}

	for _, row := range []*LLMSettings{staleSonnet46, staleSonnet45, freshSonnet46, anthropicNative, customRow} {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("seed row %q: %v", row.Name, err)
		}
	}

	if err := migrateOpenRouterDashFormModels(db); err != nil {
		t.Fatalf("migrateOpenRouterDashFormModels failed: %v", err)
	}

	want := map[string]string{
		"Stale 4-6": "anthropic/claude-sonnet-4.6",
		"Stale 4-5": "anthropic/claude-sonnet-4.5",
		"Fresh":     "anthropic/claude-sonnet-4.6",
		"Anthropic": "claude-sonnet-4-6",
		"Custom":    "openai/gpt-5.5",
	}
	for name, expected := range want {
		var row LLMSettings
		if err := db.Where("name = ?", name).First(&row).Error; err != nil {
			t.Fatalf("lookup %q: %v", name, err)
		}
		if row.Model != expected {
			t.Errorf("row %q: expected model %q, got %q", name, expected, row.Model)
		}
	}

	// Idempotent: a second run is a no-op.
	if err := migrateOpenRouterDashFormModels(db); err != nil {
		t.Fatalf("second migrateOpenRouterDashFormModels failed: %v", err)
	}
	for name, expected := range want {
		var row LLMSettings
		if err := db.Where("name = ?", name).First(&row).Error; err != nil {
			t.Fatalf("lookup %q after second run: %v", name, err)
		}
		if row.Model != expected {
			t.Errorf("row %q after second run: expected model %q, got %q", name, expected, row.Model)
		}
	}
}

func TestProviderDisplayName(t *testing.T) {
	tests := []struct {
		provider LLMProvider
		expected string
	}{
		{LLMProviderOpenAI, "OpenAI"},
		{LLMProviderAnthropic, "Anthropic"},
		{LLMProviderGoogle, "Google"},
		{LLMProviderOpenRouter, "OpenRouter"},
		{LLMProviderCustom, "Custom"},
		{LLMProviderNvidiaNIM, "NVIDIA NIM"},
		{LLMProviderMiniMax, "MiniMax"},
		{LLMProviderAntLing, "Ant Ling"},
		{LLMProvider("unknown"), "unknown"},
	}
	for _, tt := range tests {
		t.Run(string(tt.provider), func(t *testing.T) {
			if got := ProviderDisplayName(tt.provider); got != tt.expected {
				t.Errorf("ProviderDisplayName(%q) = %q, want %q", tt.provider, got, tt.expected)
			}
		})
	}
}

func TestPreMigrateLLMSettingsDropSubagent(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TABLE llm_settings (id INTEGER PRIMARY KEY, name TEXT, subagent_model TEXT, subagent_thinking_level TEXT)`).Error; err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := preMigrateLLMSettingsDropSubagent(db); err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
	}
	for _, col := range []string{"subagent_model", "subagent_thinking_level"} {
		if db.Migrator().HasColumn(&LLMSettings{}, col) {
			t.Errorf("%s still present", col)
		}
	}
}

func TestMigrateAntLingDefaultModel(t *testing.T) {
	db := setupLLMTestDB(t)
	rows := []*LLMSettings{
		// Seeded and never configured: moves to the new default.
		{Name: "Seeded", Provider: LLMProviderAntLing, Model: "Ling-2.6-1T"},
		// Configured by an operator: keeps its model (startup warning only).
		{Name: "Configured", Provider: LLMProviderAntLing, Model: "Ling-2.6-1T", APIKey: "k"},
		// Another Ant Ling model: untouched.
		{Name: "Other", Provider: LLMProviderAntLing, Model: "Ling-3.2-flash"},
		// Same id on another provider: untouched.
		{Name: "Custom", Provider: LLMProviderCustom, Model: "Ling-2.6-1T", BaseURL: "https://llm.example/v1"},
	}
	for _, row := range rows {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("seed %q: %v", row.Name, err)
		}
	}
	want := map[string]string{
		"Seeded":     "Ling-3.1-flash",
		"Configured": "Ling-2.6-1T",
		"Other":      "Ling-3.2-flash",
		"Custom":     "Ling-2.6-1T",
	}
	for run := 1; run <= 2; run++ { // idempotent
		if err := migrateAntLingDefaultModel(db); err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
		for name, expected := range want {
			var row LLMSettings
			if err := db.Where("name = ?", name).First(&row).Error; err != nil {
				t.Fatalf("lookup %q: %v", name, err)
			}
			if row.Model != expected {
				t.Errorf("run %d, row %q: model %q, want %q", run, name, row.Model, expected)
			}
		}
	}
}

// On PostgreSQL, runMigrations gets the non-cloning handle of DB.Connection.
// Two migrations in a row on that handle must not share WHERE clauses.
func TestDataMigrationsOnPinnedConnection(t *testing.T) {
	db := setupLLMTestDB(t)
	// One connection, so the pinned handle sees the same in-memory database.
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	rows := []*LLMSettings{
		{Name: "OR", Provider: LLMProviderOpenRouter, Model: "anthropic/claude-sonnet-4-6"},
		{Name: "Ling", Provider: LLMProviderAntLing, Model: antLingRetiredDefault},
	}
	for _, row := range rows {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("seed %q: %v", row.Name, err)
		}
	}
	// A statement that leaves the pinned connection waits for the only
	// pooled one; the deadline turns that hang into a failure.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = db.WithContext(ctx).Connection(func(conn *gorm.DB) error {
		conn = pinnedMigrationHandle(conn)
		if err := migrateOpenRouterDashFormModels(conn); err != nil {
			return err
		}
		return migrateAntLingDefaultModel(conn)
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"OR": "anthropic/claude-sonnet-4.6", "Ling": antLingDefault} {
		var row LLMSettings
		if err := db.Where("name = ?", name).First(&row).Error; err != nil {
			t.Fatalf("lookup %q: %v", name, err)
		}
		if row.Model != want {
			t.Errorf("row %q: model %q, want %q", name, row.Model, want)
		}
	}
}

func TestMigrateRemoveRetiredProviderPlaceholders(t *testing.T) {
	db := setupLLMTestDB(t)
	rows := []*LLMSettings{
		// Removed: seeded placeholders, never configured.
		{Name: "NVIDIA NIM", Provider: LLMProviderNvidiaNIM, Model: "meta/llama-3.3-70b-instruct"},
		{Name: "MiniMax", Provider: LLMProviderMiniMax, Model: "MiniMax-M3"},
		{Name: "Ant Ling", Provider: LLMProviderAntLing, Model: "Ling-3.1-flash"},
		// Kept: configured, active or fallback.
		{Name: "Ling prod", Provider: LLMProviderAntLing, Model: "Ling-3.1-flash", APIKey: "k"},
		{Name: "MiniMax active", Provider: LLMProviderMiniMax, Model: "MiniMax-M3", Active: true},
		{Name: "NIM fallback", Provider: LLMProviderNvidiaNIM, Model: "x", Fallback: true},
		// Kept: operator configs whose key was cleared (e.g. mid-rotation).
		{Name: "NIM staging", Provider: LLMProviderNvidiaNIM, Model: "x"},
		// Kept: other providers without a key.
		{Name: "OpenAI", Provider: LLMProviderOpenAI, Model: "gpt-5.5"},
	}
	for _, row := range rows {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("seed %q: %v", row.Name, err)
		}
	}
	for run := 1; run <= 2; run++ { // idempotent
		if err := migrateRemoveRetiredProviderPlaceholders(db); err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
		var names []string
		db.Model(&LLMSettings{}).Order("name").Pluck("name", &names)
		want := []string{"Ling prod", "MiniMax active", "NIM fallback", "NIM staging", "OpenAI"}
		if strings.Join(names, ",") != strings.Join(want, ",") {
			t.Errorf("run %d: rows %v, want %v", run, names, want)
		}
	}
}

// A row that still has its seeded name but was pointed at an endpoint or
// tuned is an operator config, not a placeholder.
func TestMigrateRemoveRetiredProviderPlaceholders_KeepsTouchedSeedRows(t *testing.T) {
	temp := 0.2
	for name, row := range map[string]*LLMSettings{
		"base_url":    {Name: "NVIDIA NIM", Provider: LLMProviderNvidiaNIM, BaseURL: "https://nim.internal/v1"},
		"temperature": {Name: "NVIDIA NIM", Provider: LLMProviderNvidiaNIM, Temperature: &temp},
	} {
		t.Run(name, func(t *testing.T) {
			db := setupLLMTestDB(t)
			if err := db.Create(row).Error; err != nil {
				t.Fatal(err)
			}
			if err := migrateRemoveRetiredProviderPlaceholders(db); err != nil {
				t.Fatal(err)
			}
			var count int64
			db.Model(&LLMSettings{}).Count(&count)
			if count != 1 {
				t.Errorf("row deleted; want it kept")
			}
		})
	}
}

// cronJobOnConfig creates a cron job that uses the given LLM config.
func cronJobOnConfig(t *testing.T, db *gorm.DB, name string, llmID uint) CronJob {
	t.Helper()
	job := CronJob{UUID: name, Name: name, Schedule: "0 * * * *", Prompt: "p", LLMSettingsID: &llmID}
	if err := db.Create(&job).Error; err != nil {
		t.Fatalf("create cron job: %v", err)
	}
	return job
}

func TestDeleteLLMSettings_ClearsCronJobs(t *testing.T) {
	db := setupLLMTestDB(t)
	if err := db.AutoMigrate(&CronJob{}); err != nil {
		t.Fatal(err)
	}
	active := &LLMSettings{Name: "Active", Provider: LLMProviderOpenAI, Active: true}
	cheap := &LLMSettings{Name: "Cheap", Provider: LLMProviderAnthropic}
	other := &LLMSettings{Name: "Other", Provider: LLMProviderAnthropic}
	for _, s := range []*LLMSettings{active, cheap, other} {
		if err := CreateLLMSettings(s); err != nil {
			t.Fatal(err)
		}
	}
	onCheap := cronJobOnConfig(t, db, "on-cheap", cheap.ID)
	onOther := cronJobOnConfig(t, db, "on-other", other.ID)

	if err := DeleteLLMSettings(cheap.ID); err != nil {
		t.Fatalf("DeleteLLMSettings: %v", err)
	}

	var got CronJob
	if err := db.First(&got, onCheap.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.LLMSettingsID != nil {
		t.Errorf("llm_settings_id = %d after the config was deleted, want NULL", *got.LLMSettingsID)
	}
	var kept CronJob
	if err := db.First(&kept, onOther.ID).Error; err != nil {
		t.Fatal(err)
	}
	if kept.LLMSettingsID == nil || *kept.LLMSettingsID != other.ID {
		t.Errorf("job on another config changed: %v", kept.LLMSettingsID)
	}
}

// TestCronJob_LLMSettingsForeignKey checks the constraint itself: with foreign
// keys enforced, a plain row delete sets the column to NULL.
func TestCronJob_LLMSettingsForeignKey(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file::memory:?_foreign_keys=1"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&LLMSettings{}, &CronJob{}); err != nil {
		t.Fatal(err)
	}
	cfg := &LLMSettings{Name: "Cheap", Provider: LLMProviderAnthropic}
	if err := db.Create(cfg).Error; err != nil {
		t.Fatal(err)
	}
	job := cronJobOnConfig(t, db, "j", cfg.ID)
	if err := db.Delete(&LLMSettings{}, cfg.ID).Error; err != nil {
		t.Fatalf("delete config: %v", err)
	}
	var got CronJob
	if err := db.First(&got, job.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.LLMSettingsID != nil {
		t.Errorf("llm_settings_id = %d, want NULL", *got.LLMSettingsID)
	}
}

// TestCronJob_LLMSettingsColumnUpgrade adds the column to a cron_jobs table
// that already has rows: they keep their data and get NULL.
func TestCronJob_LLMSettingsColumnUpgrade(t *testing.T) {
	db := setupLLMTestDB(t)
	if err := db.AutoMigrate(&CronJob{}); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		"DROP TABLE cron_jobs",
		"CREATE TABLE cron_jobs (id INTEGER PRIMARY KEY, uuid TEXT NOT NULL, name TEXT NOT NULL, schedule TEXT NOT NULL, prompt TEXT NOT NULL)",
		"INSERT INTO cron_jobs (uuid, name, schedule, prompt) VALUES ('u1', 'old', '0 * * * *', 'p')",
	} {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.AutoMigrate(&LLMSettings{}, &CronJob{}); err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	var got CronJob
	if err := db.Where("uuid = ?", "u1").First(&got).Error; err != nil {
		t.Fatal(err)
	}
	if got.Name != "old" || got.LLMSettingsID != nil {
		t.Errorf("after upgrade: name=%q llm_settings_id=%v", got.Name, got.LLMSettingsID)
	}
}
