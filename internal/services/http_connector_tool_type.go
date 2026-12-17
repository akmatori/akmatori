package services

import (
	"errors"
	"fmt"
	"log/slog"
	"sort"

	"github.com/akmatori/akmatori/internal/database"
	"gorm.io/gorm"
)

// HTTP connectors get their credentials from a tool instance whose tool type
// name equals the connector's tool_type_name (the MCP gateway calls
// ResolveToolCredentials with that name). The helpers below keep a matching
// tool_types row in step with the connector so operators can create such an
// instance from the Tools page and assign it to skills.

// connectorSettingsSchema builds the settings schema (same shape as the MCP
// gateway's settings_schema) for a connector's tool type: the base URL field
// plus the credential fields its auth method reads.
func connectorSettingsSchema(c *database.HTTPConnector) database.JSONB {
	properties := map[string]interface{}{
		c.BaseURLField: map[string]interface{}{
			"type":        "string",
			"format":      "uri",
			"description": "Base URL of the " + c.ToolTypeName + " API",
			"example":     "https://api.example.com",
		},
	}
	required := []interface{}{c.BaseURLField}

	if auth, err := c.GetAuthConfig(); err == nil && auth != nil {
		tokenField := auth.TokenField
		if tokenField == "" {
			tokenField = "token" // gateway default (httpconnector.injectAuth)
		}
		switch auth.Method {
		case database.HTTPConnectorAuthBearer:
			properties[tokenField] = map[string]interface{}{
				"type": "string", "secret": true, "description": "Bearer token",
			}
			required = append(required, tokenField)
		case database.HTTPConnectorAuthAPIKey:
			header := auth.HeaderName
			if header == "" {
				header = "X-API-Key"
			}
			properties[tokenField] = map[string]interface{}{
				"type": "string", "secret": true, "description": "API key (sent in the " + header + " header)",
			}
			required = append(required, tokenField)
		case database.HTTPConnectorAuthBasic:
			properties["username"] = map[string]interface{}{"type": "string", "description": "Username"}
			properties["password"] = map[string]interface{}{"type": "string", "secret": true, "description": "Password"}
			required = append(required, "username")
		}
	}

	return database.JSONB{
		"type":       "object",
		"required":   required,
		"properties": properties,
	}
}

// connectorToolTypeDescription is the tool type description for a connector.
func connectorToolTypeDescription(c *database.HTTPConnector) string {
	if c.Description != "" {
		return c.Description
	}
	return "HTTP connector " + c.ToolTypeName
}

// ensureConnectorToolType creates or refreshes the tool_types row for a
// connector. When previousName is set and differs (a rename), the old row is
// renamed so existing tool instances follow the connector; if a row with the
// new name already exists, the old row is dropped when no instance uses it.
// Fields recorded as secret stay secret in the new schema (keepSecretFields);
// on a rename onto an existing row the secret fields of both rows are kept.
func ensureConnectorToolType(tx *gorm.DB, c *database.HTTPConnector, previousName string) error {
	schema := connectorSettingsSchema(c)
	fields := map[string]interface{}{
		"description": connectorToolTypeDescription(c),
		"schema":      schema,
	}

	var current database.ToolType
	err := tx.Where("name = ?", c.ToolTypeName).First(&current).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return fmt.Errorf("failed to look up tool type %q: %w", c.ToolTypeName, err)
	}
	currentExists := err == nil

	if previousName != "" && previousName != c.ToolTypeName {
		var old database.ToolType
		oldErr := tx.Where("name = ?", previousName).First(&old).Error
		if oldErr != nil && !errors.Is(oldErr, gorm.ErrRecordNotFound) {
			return fmt.Errorf("failed to look up tool type %q: %w", previousName, oldErr)
		}
		if oldErr == nil {
			// The connector's secret history follows it, also onto a
			// tool type that already has the new name.
			if err := keepSecretFields(tx, &old, schema); err != nil {
				return err
			}
			if !currentExists {
				fields["name"] = c.ToolTypeName
				if err := tx.Model(&database.ToolType{}).Where("id = ?", old.ID).Updates(fields).Error; err != nil {
					return fmt.Errorf("failed to rename tool type %q to %q: %w", previousName, c.ToolTypeName, err)
				}
				return nil
			}
			if err := deleteToolTypeIfUnused(tx, previousName); err != nil {
				return err
			}
		}
	}

	if currentExists {
		if err := keepSecretFields(tx, &current, schema); err != nil {
			return err
		}
		if err := tx.Model(&database.ToolType{}).Where("id = ?", current.ID).Updates(fields).Error; err != nil {
			return fmt.Errorf("failed to update tool type %q: %w", c.ToolTypeName, err)
		}
		return nil
	}

	tt := database.ToolType{
		Name:        c.ToolTypeName,
		Description: fields["description"].(string),
		Schema:      schema,
	}
	if err := tx.Create(&tt).Error; err != nil {
		return fmt.Errorf("failed to create tool type %q: %w", c.ToolTypeName, err)
	}
	return nil
}

// keepSecretFields records in the new schema's secret_fields list every
// field that is secret for tt now, so no schema edit can unmask it: the names
// already listed, every property the current schema marks secret, and every
// field an instance holds a value in that is secret under the current schema
// (such as an auth field left behind by an earlier change). Names are never
// removed; a field listed there stays masked even if the new schema declares
// it public. Names already in the new schema's list are kept as well, so
// calls for several tool types merge their lists.
func keepSecretFields(tx *gorm.DB, tt *database.ToolType, schema database.JSONB) error {
	keep := map[string]struct{}{}
	for _, name := range database.ToolSchemaSecretFields(schema) {
		keep[name] = struct{}{}
	}
	for _, name := range database.ToolSchemaSecretFields(tt.Schema) {
		keep[name] = struct{}{}
	}
	props, _ := tt.Schema["properties"].(map[string]interface{})
	for name, raw := range props {
		if prop, ok := raw.(map[string]interface{}); ok && prop["secret"] == true {
			keep[name] = struct{}{}
		}
	}

	var instances []database.ToolInstance
	if err := tx.Where("tool_type_id = ?", tt.ID).Find(&instances).Error; err != nil {
		return fmt.Errorf("failed to list instances of tool type %q: %w", tt.Name, err)
	}
	for _, inst := range instances {
		for key, value := range inst.Settings {
			if value == nil || value == "" {
				continue
			}
			if database.IsToolSecretSettingFor(tt.Schema, key) {
				keep[key] = struct{}{}
			}
		}
	}

	if len(keep) == 0 {
		return nil
	}
	names := make([]string, 0, len(keep))
	for name := range keep {
		names = append(names, name)
	}
	sort.Strings(names)
	list := make([]interface{}, len(names))
	for i, name := range names {
		list[i] = name
	}
	schema[database.ToolSchemaSecretFieldsKey] = list
	return nil
}

// deleteToolTypeIfUnused removes the named tool type unless a tool instance
// still references it. Missing rows are not an error.
func deleteToolTypeIfUnused(tx *gorm.DB, name string) error {
	var tt database.ToolType
	if err := tx.Where("name = ?", name).First(&tt).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return fmt.Errorf("failed to look up tool type %q: %w", name, err)
	}
	var inUse int64
	if err := tx.Model(&database.ToolInstance{}).Where("tool_type_id = ?", tt.ID).Count(&inUse).Error; err != nil {
		return fmt.Errorf("failed to count instances of tool type %q: %w", name, err)
	}
	if inUse > 0 {
		slog.Info("keeping tool type of deleted HTTP connector: tool instances still use it",
			"tool_type", name, "instances", inUse)
		return nil
	}
	if err := tx.Delete(&database.ToolType{}, tt.ID).Error; err != nil {
		return fmt.Errorf("failed to delete tool type %q: %w", name, err)
	}
	return nil
}

// EnsureConnectorToolTypes backfills tool types for every HTTP connector.
// Connectors created before tool types were synced have none, so their
// tools could never resolve credentials. Safe to run on every startup.
func (s *HTTPConnectorService) EnsureConnectorToolTypes() error {
	var connectors []database.HTTPConnector
	if err := s.db.Find(&connectors).Error; err != nil {
		return fmt.Errorf("failed to list HTTP connectors: %w", err)
	}
	for i := range connectors {
		c := &connectors[i]
		if isReservedToolNamespace(c.ToolTypeName) {
			continue
		}
		if err := ensureConnectorToolType(s.db, c, ""); err != nil {
			return err
		}
	}
	return nil
}
