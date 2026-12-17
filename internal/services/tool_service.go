package services

import (
	"fmt"
	"strings"
	"time"

	"github.com/akmatori/akmatori/internal/database"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// SSHKeyEntry represents an SSH key without the private key content (for listing)
type SSHKeyEntry struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	IsDefault bool   `json:"is_default"`
	CreatedAt string `json:"created_at"`
}

// SSHKeyFull represents an SSH key with all fields (for internal use)
type SSHKeyFull struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	PrivateKey string `json:"private_key"`
	IsDefault  bool   `json:"is_default"`
	CreatedAt  string `json:"created_at"`
}

// ToolService manages tool types and instances
type ToolService struct {
	db *gorm.DB
}

// NewToolService creates a new tool service
func NewToolService() *ToolService {
	return &ToolService{
		db: database.GetDB(),
	}
}

// CreateToolInstance creates a new tool instance.
// If logicalName is non-empty it is sanitized via SlugifyLogicalName; otherwise it is derived from name.
func (s *ToolService) CreateToolInstance(toolTypeID uint, name string, logicalName string, settings database.JSONB) (*database.ToolInstance, error) {
	// Validate that the tool type exists before attempting to create the instance.
	var toolType database.ToolType
	if err := s.db.First(&toolType, toolTypeID).Error; err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, fmt.Errorf("validation failed: tool type with ID %d not found", toolTypeID)
		}
		return nil, fmt.Errorf("failed to validate tool type: %w", err)
	}

	if logicalName == "" {
		logicalName = database.SlugifyLogicalName(name)
	} else {
		logicalName = database.SlugifyLogicalName(logicalName)
	}
	if logicalName == "" {
		return nil, fmt.Errorf("validation failed: logical name resolves to empty after sanitization")
	}

	// A settings object copied from an API response carries masks: with
	// nothing stored they would become the credential itself.
	database.RestoreToolSecretSettings(settings, nil, toolType.Schema)

	instance := &database.ToolInstance{
		ToolTypeID:  toolTypeID,
		Name:        name,
		LogicalName: logicalName,
		Settings:    settings,
		Enabled:     true,
	}

	if err := s.db.Create(instance).Error; err != nil {
		return nil, fmt.Errorf("failed to create tool instance: %w", err)
	}

	// The caller redacts by the tool type: attach the one already loaded.
	instance.ToolType = toolType
	return instance, nil
}

// GetToolInstance retrieves a tool instance by ID
func (s *ToolService) GetToolInstance(id uint) (*database.ToolInstance, error) {
	var instance database.ToolInstance
	if err := s.db.Preload("ToolType").First(&instance, id).Error; err != nil {
		return nil, fmt.Errorf("failed to get tool instance: %w", err)
	}
	return &instance, nil
}

// ToolInstanceUpdate is a partial update for a tool instance. A nil field
// leaves the stored value unchanged.
type ToolInstanceUpdate struct {
	Name *string
	// LogicalName: nil = unchanged; "" = re-derive from the (new or stored)
	// name; anything else is sanitized via SlugifyLogicalName.
	LogicalName *string
	// Settings replaces the stored settings object when non-nil. The ssh_keys
	// of a built-in type are always kept from the stored row (managed via the
	// SSH key endpoints), and secret keys that are omitted or sent as database.ToolSecretMask keep
	// their stored value.
	Settings *database.JSONB
	Enabled  *bool
}

// UpdateToolInstance applies a partial update to a tool instance.
func (s *ToolService) UpdateToolInstance(id uint, upd ToolInstanceUpdate) error {
	var existing database.ToolInstance
	if err := s.db.Preload("ToolType").First(&existing, id).Error; err != nil {
		return fmt.Errorf("failed to find tool instance: %w", err)
	}

	updates := map[string]interface{}{}

	name := existing.Name
	if upd.Name != nil {
		name = strings.TrimSpace(*upd.Name)
		if name == "" {
			return fmt.Errorf("validation failed: name cannot be empty")
		}
		updates["name"] = name
	}

	if upd.LogicalName != nil {
		logicalName := *upd.LogicalName
		if logicalName == "" {
			logicalName = database.SlugifyLogicalName(name)
		} else {
			logicalName = database.SlugifyLogicalName(logicalName)
		}
		if logicalName == "" {
			return fmt.Errorf("validation failed: logical name resolves to empty after sanitization")
		}
		updates["logical_name"] = logicalName
	}

	if upd.Settings != nil {
		settings := make(database.JSONB, len(*upd.Settings))
		for k, v := range *upd.Settings {
			settings[k] = v
		}
		// Always preserve managed ssh_keys from existing settings - they change only via the SSH key endpoints
		if database.ManagesSSHKeys(existing.ToolType.Schema) {
			if existingKeys, ok := existing.Settings["ssh_keys"]; ok {
				settings["ssh_keys"] = existingKeys
			} else {
				delete(settings, "ssh_keys")
			}
		}
		database.RestoreToolSecretSettings(settings, existing.Settings, existing.ToolType.Schema)
		updates["settings"] = settings
	}

	if upd.Enabled != nil {
		updates["enabled"] = *upd.Enabled
	}

	if len(updates) == 0 {
		return nil
	}

	if err := s.db.Model(&database.ToolInstance{}).Where("id = ?", id).Updates(updates).Error; err != nil {
		return fmt.Errorf("failed to update tool instance: %w", err)
	}

	return nil
}

// DeleteToolInstance deletes a tool instance.
func (s *ToolService) DeleteToolInstance(id uint) error {
	if err := s.db.Delete(&database.ToolInstance{}, id).Error; err != nil {
		return fmt.Errorf("failed to delete tool instance: %w", err)
	}
	return nil
}

// ListToolTypes lists all tool types
func (s *ToolService) ListToolTypes() ([]database.ToolType, error) {
	var toolTypes []database.ToolType
	if err := s.db.Find(&toolTypes).Error; err != nil {
		return nil, fmt.Errorf("failed to list tool types: %w", err)
	}
	return toolTypes, nil
}

// ListToolInstances lists all tool instances
func (s *ToolService) ListToolInstances() ([]database.ToolInstance, error) {
	var instances []database.ToolInstance
	if err := s.db.Preload("ToolType").Find(&instances).Error; err != nil {
		return nil, fmt.Errorf("failed to list tool instances: %w", err)
	}
	return instances, nil
}

// EnsureToolTypes ensures the basic tool types exist in the database
func (s *ToolService) EnsureToolTypes() error {
	toolTypes := []database.ToolType{
		{Name: "ssh", Description: "SSH remote command execution tool"},
		{Name: "zabbix", Description: "Zabbix monitoring integration"},
		{Name: "victoria_metrics", Description: "VictoriaMetrics time-series database integration"},
		{Name: "catchpoint", Description: "Catchpoint Digital Experience Monitoring integration"},
		{Name: "postgresql", Description: "PostgreSQL database integration for read-only queries and diagnostics"},
		{Name: "grafana", Description: "Grafana observability platform integration"},
		{Name: "pagerduty", Description: "PagerDuty incident management integration"},
		{Name: "clickhouse", Description: "ClickHouse read-only query and OLAP diagnostics integration"},
		{Name: "netbox", Description: "NetBox CMDB integration for DCIM, IPAM, circuits, virtualization, and tenancy"},
		{Name: "kubernetes", Description: "Kubernetes read-only diagnostics for pods, deployments, nodes, services, events, and logs"},
		{Name: "jira", Description: "Jira issue tracking integration (Cloud and Server/Data Center) for searching, viewing, commenting, and transitioning issues"},
		{Name: "gitea", Description: "Gitea pull requests for pre-merge review: pull request details, changed files, diffs, comments and repository files"},
		{Name: "github", Description: "GitHub pull requests for pre-merge review: pull request details, changed files, diffs, comments, reviews and repository files"},
		{Name: "google_drive", Description: "Google Drive, Docs, Sheets and Slides via a service account: search and read files, read Sheets ranges, append or update Sheets rows"},
		{Name: "git_repo", Description: "Read-only mirror of a git repository, fetched on an interval; agents read it on disk with git and rg"},
		{Name: "incidents", Description: "Read-only access to Akmatori's own incidents (list and get) for digests and reporting"},
		{Name: "proposals", Description: "Create, inspect, and revise self-improvement proposals reviewed by operators in the Proposals tab"},
		{Name: "events", Description: "Search Akmatori's inbound events (alerts, changes, info, requests); cron runs report problems as alert events"},
	}

	for _, tt := range toolTypes {
		var existing database.ToolType
		result := s.db.Where("name = ?", tt.Name).First(&existing)
		if result.Error != nil {
			// Create if not exists
			if err := s.db.Create(&tt).Error; err != nil {
				return fmt.Errorf("failed to create tool type %s: %w", tt.Name, err)
			}
		}
	}

	// Seed a credential-less ToolInstance for "incidents" so it appears in pickers immediately.
	var incidentsType database.ToolType
	if err := s.db.Where("name = ?", "incidents").First(&incidentsType).Error; err != nil {
		return fmt.Errorf("failed to find incidents tool type: %w", err)
	}
	// Use ON CONFLICT DO NOTHING + re-read to avoid a TOCTOU race: two API processes
	// starting simultaneously can both find no row and race to insert; one would fail
	// on the unique (logical_name) constraint with FirstOrCreate. The insert is a
	// no-op when the row already exists; the subsequent SELECT always reads the winner.
	incidentsInstance := database.ToolInstance{
		ToolTypeID:  incidentsType.ID,
		LogicalName: "incidents",
		Name:        "Incidents",
		Settings:    database.JSONB{},
		Enabled:     true,
	}
	if err := s.db.Clauses(clause.OnConflict{DoNothing: true}).Create(&incidentsInstance).Error; err != nil {
		return fmt.Errorf("failed to seed incidents tool instance: %w", err)
	}
	if err := s.db.Where("logical_name = ?", "incidents").First(&incidentsInstance).Error; err != nil {
		return fmt.Errorf("failed to read incidents tool instance: %w", err)
	}

	// Seed a credential-less ToolInstance for "proposals" the same way.
	var proposalsType database.ToolType
	if err := s.db.Where("name = ?", "proposals").First(&proposalsType).Error; err != nil {
		return fmt.Errorf("failed to find proposals tool type: %w", err)
	}
	proposalsInstance := database.ToolInstance{
		ToolTypeID:  proposalsType.ID,
		LogicalName: "proposals",
		Name:        "Proposals",
		Settings:    database.JSONB{},
		Enabled:     true,
	}
	if err := s.db.Clauses(clause.OnConflict{DoNothing: true}).Create(&proposalsInstance).Error; err != nil {
		return fmt.Errorf("failed to seed proposals tool instance: %w", err)
	}
	if err := s.db.Where("logical_name = ?", "proposals").First(&proposalsInstance).Error; err != nil {
		return fmt.Errorf("failed to read proposals tool instance: %w", err)
	}

	// Seed a credential-less ToolInstance for "events" the same way. Every
	// agent run is allowed it (see withEventsTool); the instance makes it
	// visible in the tool pickers and its logical name is the routing hint.
	var eventsType database.ToolType
	if err := s.db.Where("name = ?", "events").First(&eventsType).Error; err != nil {
		return fmt.Errorf("failed to find events tool type: %w", err)
	}
	eventsInstance := database.ToolInstance{
		ToolTypeID:  eventsType.ID,
		LogicalName: "events",
		Name:        "Events",
		Settings:    database.JSONB{},
		Enabled:     true,
	}
	if err := s.db.Clauses(clause.OnConflict{DoNothing: true}).Create(&eventsInstance).Error; err != nil {
		return fmt.Errorf("failed to seed events tool instance: %w", err)
	}

	return nil
}

// getSSHKeyInstance loads a tool instance for the SSH key endpoints. Only a
// type without a stored schema (the SSH tool) keeps a key list in ssh_keys;
// for a connector type the name is an ordinary field, so it is refused.
func (s *ToolService) getSSHKeyInstance(toolInstanceID uint) (*database.ToolInstance, error) {
	instance, err := s.GetToolInstance(toolInstanceID)
	if err != nil {
		return nil, err
	}
	if !database.ManagesSSHKeys(instance.ToolType.Schema) {
		return nil, fmt.Errorf("validation failed: tool type %q has no SSH keys", instance.ToolType.Name)
	}
	return instance, nil
}

// GetSSHKeys returns all SSH keys for a tool instance (without private key content)
func (s *ToolService) GetSSHKeys(toolInstanceID uint) ([]SSHKeyEntry, error) {
	instance, err := s.getSSHKeyInstance(toolInstanceID)
	if err != nil {
		return nil, err
	}

	keys := s.extractSSHKeys(instance.Settings)
	result := make([]SSHKeyEntry, 0, len(keys))
	for _, key := range keys {
		result = append(result, SSHKeyEntry{
			ID:        key.ID,
			Name:      key.Name,
			IsDefault: key.IsDefault,
			CreatedAt: key.CreatedAt,
		})
	}

	return result, nil
}

// AddSSHKey adds a new SSH key to a tool instance
func (s *ToolService) AddSSHKey(toolInstanceID uint, name string, privateKey string, setAsDefault bool) (*SSHKeyEntry, error) {
	instance, err := s.getSSHKeyInstance(toolInstanceID)
	if err != nil {
		return nil, err
	}

	// Validate that name is unique
	existingKeys := s.extractSSHKeys(instance.Settings)
	for _, key := range existingKeys {
		if key.Name == name {
			return nil, fmt.Errorf("SSH key with name '%s' already exists", name)
		}
	}

	// Create new key
	newKey := SSHKeyFull{
		ID:         uuid.New().String(),
		Name:       name,
		PrivateKey: privateKey,
		IsDefault:  setAsDefault || len(existingKeys) == 0, // First key is always default
		CreatedAt:  time.Now().Format(time.RFC3339),
	}

	// If setting as default, unset other defaults
	if newKey.IsDefault {
		for i := range existingKeys {
			existingKeys[i].IsDefault = false
		}
	}

	// Add new key to list
	existingKeys = append(existingKeys, newKey)

	// Update settings
	if instance.Settings == nil {
		instance.Settings = make(database.JSONB)
	}
	instance.Settings["ssh_keys"] = s.keysToInterface(existingKeys)

	if err := s.db.Model(&database.ToolInstance{}).Where("id = ?", toolInstanceID).Update("settings", instance.Settings).Error; err != nil {
		return nil, fmt.Errorf("failed to save SSH key: %w", err)
	}

	return &SSHKeyEntry{
		ID:        newKey.ID,
		Name:      newKey.Name,
		IsDefault: newKey.IsDefault,
		CreatedAt: newKey.CreatedAt,
	}, nil
}

// UpdateSSHKey updates an SSH key's name or default status
func (s *ToolService) UpdateSSHKey(toolInstanceID uint, keyID string, name *string, setAsDefault *bool) (*SSHKeyEntry, error) {
	instance, err := s.getSSHKeyInstance(toolInstanceID)
	if err != nil {
		return nil, err
	}

	keys := s.extractSSHKeys(instance.Settings)
	var targetKey *SSHKeyFull
	var targetIndex int

	for i := range keys {
		if keys[i].ID == keyID {
			targetKey = &keys[i]
			targetIndex = i
			break
		}
	}

	if targetKey == nil {
		return nil, fmt.Errorf("SSH key with ID '%s' not found", keyID)
	}

	// Update name if provided
	if name != nil && *name != "" {
		// Check for name uniqueness
		for i, key := range keys {
			if i != targetIndex && key.Name == *name {
				return nil, fmt.Errorf("SSH key with name '%s' already exists", *name)
			}
		}
		targetKey.Name = *name
	}

	// Update default status if provided
	if setAsDefault != nil && *setAsDefault {
		for i := range keys {
			keys[i].IsDefault = (i == targetIndex)
		}
	}

	keys[targetIndex] = *targetKey

	// Update settings
	instance.Settings["ssh_keys"] = s.keysToInterface(keys)

	if err := s.db.Model(&database.ToolInstance{}).Where("id = ?", toolInstanceID).Update("settings", instance.Settings).Error; err != nil {
		return nil, fmt.Errorf("failed to update SSH key: %w", err)
	}

	return &SSHKeyEntry{
		ID:        targetKey.ID,
		Name:      targetKey.Name,
		IsDefault: targetKey.IsDefault,
		CreatedAt: targetKey.CreatedAt,
	}, nil
}

// DeleteSSHKey deletes an SSH key from a tool instance
func (s *ToolService) DeleteSSHKey(toolInstanceID uint, keyID string) error {
	instance, err := s.getSSHKeyInstance(toolInstanceID)
	if err != nil {
		return err
	}

	keys := s.extractSSHKeys(instance.Settings)
	var targetIndex = -1
	var isDefault bool

	for i, key := range keys {
		if key.ID == keyID {
			targetIndex = i
			isDefault = key.IsDefault
			break
		}
	}

	if targetIndex == -1 {
		return fmt.Errorf("SSH key with ID '%s' not found", keyID)
	}

	// Check if key is in use by any host
	if hosts, ok := instance.Settings["ssh_hosts"].([]interface{}); ok {
		for _, hostData := range hosts {
			if hostMap, ok := hostData.(map[string]interface{}); ok {
				if hostKeyID, ok := hostMap["key_id"].(string); ok && hostKeyID == keyID {
					hostname := "unknown"
					if h, ok := hostMap["hostname"].(string); ok {
						hostname = h
					}
					return fmt.Errorf("cannot delete key: it is used by host '%s'", hostname)
				}
			}
		}
	}

	// Cannot delete the only key or the default key if it's the last one
	if len(keys) == 1 {
		return fmt.Errorf("cannot delete the only SSH key")
	}

	// Remove the key
	keys = append(keys[:targetIndex], keys[targetIndex+1:]...)

	// If we deleted the default key, make the first remaining key the default
	if isDefault && len(keys) > 0 {
		keys[0].IsDefault = true
	}

	// Update settings
	instance.Settings["ssh_keys"] = s.keysToInterface(keys)

	if err := s.db.Model(&database.ToolInstance{}).Where("id = ?", toolInstanceID).Update("settings", instance.Settings).Error; err != nil {
		return fmt.Errorf("failed to delete SSH key: %w", err)
	}

	return nil
}

// extractSSHKeys extracts SSH keys from tool instance settings
func (s *ToolService) extractSSHKeys(settings database.JSONB) []SSHKeyFull {
	var keys []SSHKeyFull

	keysData, ok := settings["ssh_keys"].([]interface{})
	if !ok {
		return keys
	}

	for _, keyData := range keysData {
		keyMap, ok := keyData.(map[string]interface{})
		if !ok {
			continue
		}

		key := SSHKeyFull{}
		if id, ok := keyMap["id"].(string); ok {
			key.ID = id
		}
		if name, ok := keyMap["name"].(string); ok {
			key.Name = name
		}
		if privateKey, ok := keyMap["private_key"].(string); ok {
			key.PrivateKey = privateKey
		}
		if isDefault, ok := keyMap["is_default"].(bool); ok {
			key.IsDefault = isDefault
		}
		if createdAt, ok := keyMap["created_at"].(string); ok {
			key.CreatedAt = createdAt
		}

		if key.ID != "" {
			keys = append(keys, key)
		}
	}

	return keys
}

// keysToInterface converts SSH keys to interface slice for JSONB storage
func (s *ToolService) keysToInterface(keys []SSHKeyFull) []interface{} {
	result := make([]interface{}, len(keys))
	for i, key := range keys {
		result[i] = map[string]interface{}{
			"id":          key.ID,
			"name":        key.Name,
			"private_key": key.PrivateKey,
			"is_default":  key.IsDefault,
			"created_at":  key.CreatedAt,
		}
	}
	return result
}
