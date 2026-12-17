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

// errToolTypeChanged reports that a tool type row changed between the read
// and the conditional write of syncConnectorToolType.
var errToolTypeChanged = errors.New("tool type changed concurrently")

// errConnectorChanged reports that an HTTP connector row changed after it
// was read, so a schema built from that read may be stale.
var errConnectorChanged = errors.New("HTTP connector changed concurrently")

// toolTypeSyncAttempts bounds the retries after errToolTypeChanged and
// errConnectorChanged.
const toolTypeSyncAttempts = 5

// ensureConnectorToolType creates or refreshes the tool_types row for a
// connector. When previousName is set and differs (a rename), the old row is
// renamed so existing tool instances follow the connector; if a row with the
// new name already exists, the old row is dropped when no instance uses it.
// Fields recorded as secret stay secret in the new schema (keepSecretFields);
// on a rename onto an existing row the secret fields of both rows are kept.
// A row written by someone else in the meantime is read again and merged.
func ensureConnectorToolType(tx *gorm.DB, c *database.HTTPConnector, previousName string) error {
	// The schema is reused across attempts: keepSecretFields only adds
	// names, so the history merged from a row this transaction already
	// dropped is not lost.
	schema := connectorSettingsSchema(c)
	var err error
	for attempt := 0; attempt < toolTypeSyncAttempts; attempt++ {
		if err = syncConnectorToolType(tx, c, previousName, schema, nil); !errors.Is(err, errToolTypeChanged) {
			return err
		}
	}
	return fmt.Errorf("failed to update tool type %q: %w", c.ToolTypeName, err)
}

// syncConnectorToolType is one attempt of ensureConnectorToolType. A row is
// written only if it is still the version that was read (updated_at), so a
// stale schema never replaces a newer secret declaration; otherwise it
// returns errToolTypeChanged. connectorCurrent, if set, runs after the tool
// type is read and before anything is written; it reports whether c is still
// the stored connector (errConnectorChanged if not), so a schema built from an
// older connector is never written over a tool type of a newer one.
func syncConnectorToolType(tx *gorm.DB, c *database.HTTPConnector, previousName string, schema database.JSONB, connectorCurrent func() error) error {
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
	if connectorCurrent != nil {
		if err := connectorCurrent(); err != nil {
			return err
		}
	}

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
				if err := updateToolTypeIfUnchanged(tx, &old, fields); err != nil {
					return err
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
		return updateToolTypeIfUnchanged(tx, &current, fields)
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

// updateToolTypeIfUnchanged writes fields to tt's row only if the row still
// has the updated_at that was read; else it returns errToolTypeChanged.
func updateToolTypeIfUnchanged(tx *gorm.DB, tt *database.ToolType, fields map[string]interface{}) error {
	res := tx.Model(&database.ToolType{}).
		Where("id = ? AND updated_at = ?", tt.ID, tt.UpdatedAt).
		Updates(fields)
	if res.Error != nil {
		return fmt.Errorf("failed to update tool type %q: %w", tt.Name, res.Error)
	}
	if res.RowsAffected == 0 {
		return errToolTypeChanged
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
// tools could never resolve credentials. Safe to run on every startup, also
// while another process edits connectors: when a tool type changes under it,
// the connector is read again before the next attempt.
func (s *HTTPConnectorService) EnsureConnectorToolTypes() error {
	var connectors []database.HTTPConnector
	if err := s.db.Find(&connectors).Error; err != nil {
		return fmt.Errorf("failed to list HTTP connectors: %w", err)
	}
	for i := range connectors {
		if err := s.backfillConnectorToolType(&connectors[i]); err != nil {
			return err
		}
	}
	return nil
}

// backfillConnectorToolType syncs one connector's tool type for the startup
// backfill. The connector was read before the tool type: after reading the
// tool type it checks that the connector is unchanged, and the tool type is
// written only if it is unchanged too. On either conflict both are read again.
func (s *HTTPConnectorService) backfillConnectorToolType(c *database.HTTPConnector) error {
	for attempt := 0; ; attempt++ {
		if isReservedToolNamespace(c.ToolTypeName) {
			return nil
		}
		readAt := c.UpdatedAt
		connectorCurrent := func() error {
			var stored database.HTTPConnector
			if err := s.db.Select("id", "updated_at").First(&stored, c.ID).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return errConnectorChanged
				}
				return fmt.Errorf("failed to reload HTTP connector %d: %w", c.ID, err)
			}
			if !stored.UpdatedAt.Equal(readAt) {
				return errConnectorChanged
			}
			return nil
		}
		err := syncConnectorToolType(s.db, c, "", connectorSettingsSchema(c), connectorCurrent)
		if !errors.Is(err, errToolTypeChanged) && !errors.Is(err, errConnectorChanged) {
			return err
		}
		if attempt+1 >= toolTypeSyncAttempts {
			return fmt.Errorf("failed to update tool type %q: %w", c.ToolTypeName, err)
		}
		var fresh database.HTTPConnector
		if err := s.db.First(&fresh, c.ID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return fmt.Errorf("failed to reload HTTP connector %d: %w", c.ID, err)
		}
		*c = fresh
	}
}
