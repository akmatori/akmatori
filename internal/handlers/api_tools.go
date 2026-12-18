package handlers

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/akmatori/akmatori/internal/api"
	"github.com/akmatori/akmatori/internal/database"
	"github.com/akmatori/akmatori/internal/services"
)

// handleToolTypes handles GET /api/tool-types
func (h *APIHandler) handleToolTypes(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		api.RespondError(w, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}

	toolTypes, err := h.toolService.ListToolTypes()
	if err != nil {
		api.RespondError(w, http.StatusInternalServerError, "Failed to get tool types")
		return
	}

	api.RespondJSON(w, http.StatusOK, toolTypes)
}

// handleTools handles GET /api/tools and POST /api/tools
func (h *APIHandler) handleTools(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		instances, err := h.toolService.ListToolInstances()
		if err != nil {
			api.RespondError(w, http.StatusInternalServerError, "Failed to get tools")
			return
		}
		redactToolInstances(instances)
		api.RespondJSON(w, http.StatusOK, instances)

	case http.MethodPost:
		var req api.CreateToolInstanceRequest
		if err := api.DecodeJSON(r, &req); err != nil {
			api.RespondError(w, http.StatusBadRequest, err.Error())
			return
		}

		if !h.checkConnectorTarget(w, r, req.ConnectorUUID) {
			return
		}
		if !h.checkConnectorToolSlot(w, r, req.ConnectorUUID) {
			return
		}
		if managed, err := h.isManagedToolType(req.ToolTypeID); err == nil && managed {
			api.RespondError(w, http.StatusBadRequest, "this tool type belongs to an MCP server; add the MCP server as a connector instead")
			return
		}

		instance, err := h.toolService.CreateToolInstance(req.ToolTypeID, req.Name, req.LogicalName, req.Settings)
		if err != nil {
			if containsString(err.Error(), "validation failed") {
				api.RespondError(w, http.StatusBadRequest, err.Error())
			} else if containsString(err.Error(), "already exists") || containsString(err.Error(), "UNIQUE constraint") || containsString(err.Error(), "duplicate key") {
				api.RespondError(w, http.StatusConflict, toolConflictMessage(err))
			} else {
				api.RespondError(w, http.StatusInternalServerError, "Failed to create tool instance")
			}
			return
		}

		h.linkNewPart(services.PartToolInstance, instance.ID, req.ConnectorUUID)
		if fresh, err := h.toolService.GetToolInstance(instance.ID); err == nil && fresh != nil {
			instance = fresh
		}
		h.regenerateConnectedTools()
		redactToolInstance(instance)
		api.RespondJSON(w, http.StatusCreated, instance)

	default:
		api.RespondError(w, http.StatusMethodNotAllowed, "Method not allowed")
	}
}

// handleToolByID handles GET /api/tools/:id, PUT /api/tools/:id, DELETE /api/tools/:id
// Also handles /api/tools/:id/ssh-keys routes
func (h *APIHandler) handleToolByID(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path[len("/api/tools/"):]
	parts := strings.Split(path, "/")

	id, err := strconv.ParseUint(parts[0], 10, 32)
	if err != nil {
		api.RespondError(w, http.StatusBadRequest, "Invalid tool ID")
		return
	}

	if len(parts) >= 2 && parts[1] == "ssh-keys" {
		if len(parts) == 2 {
			h.handleSSHKeys(w, r, uint(id))
		} else if len(parts) == 3 {
			h.handleSSHKeyByID(w, r, uint(id), parts[2])
		}
		return
	}

	switch r.Method {
	case http.MethodGet:
		instance, err := h.toolService.GetToolInstance(uint(id))
		if err != nil {
			api.RespondError(w, http.StatusNotFound, "Tool not found")
			return
		}

		redactToolInstance(instance)
		api.RespondJSON(w, http.StatusOK, instance)

	case http.MethodPut:
		if h.rejectManagedTool(w, uint(id)) {
			return
		}
		var req api.UpdateToolInstanceRequest
		if err := api.DecodeJSON(r, &req); err != nil {
			api.RespondError(w, http.StatusBadRequest, err.Error())
			return
		}

		upd := services.ToolInstanceUpdate{
			Name:        req.Name,
			LogicalName: req.LogicalName,
			Settings:    req.Settings,
			Enabled:     req.Enabled,
		}
		if err := h.toolService.UpdateToolInstance(uint(id), upd); err != nil {
			if containsString(err.Error(), "validation failed") {
				api.RespondError(w, http.StatusBadRequest, err.Error())
			} else if containsString(err.Error(), "not found") || containsString(err.Error(), "record not found") {
				api.RespondError(w, http.StatusNotFound, err.Error())
			} else if containsString(err.Error(), "already exists") || containsString(err.Error(), "UNIQUE constraint") || containsString(err.Error(), "duplicate key") {
				api.RespondError(w, http.StatusConflict, toolConflictMessage(err))
			} else {
				api.RespondError(w, http.StatusInternalServerError, "Failed to update tool")
			}
			return
		}

		h.regenerateConnectedTools()
		instance, err := h.toolService.GetToolInstance(uint(id))
		if err != nil {
			api.RespondError(w, http.StatusInternalServerError, "Failed to reload tool")
			return
		}
		redactToolInstance(instance)
		api.RespondJSON(w, http.StatusOK, instance)

	case http.MethodDelete:
		if h.rejectManagedTool(w, uint(id)) {
			return
		}
		if err := h.toolService.DeleteToolInstance(uint(id)); err != nil {
			api.RespondError(w, http.StatusInternalServerError, "Failed to delete tool")
			return
		}
		h.afterPartDeleted()
		h.regenerateConnectedTools()
		api.RespondNoContent(w)

	default:
		api.RespondError(w, http.StatusMethodNotAllowed, "Method not allowed")
	}
}

// isManagedToolType reports whether a tool type is the managed type of an
// MCP server.
func (h *APIHandler) isManagedToolType(toolTypeID uint) (bool, error) {
	db := database.GetDB()
	if db == nil {
		return false, nil
	}
	var tt database.ToolType
	if err := db.Select("kind").First(&tt, toolTypeID).Error; err != nil {
		return false, err
	}
	return tt.Kind == database.ToolTypeKindMCP, nil
}

// rejectManagedTool answers 409 for the tool instance an MCP server owns:
// it changes only through /api/mcp-servers. Returns true when it answered.
func (h *APIHandler) rejectManagedTool(w http.ResponseWriter, id uint) bool {
	instance, err := h.toolService.GetToolInstance(id)
	if err != nil || instance == nil || instance.ToolType.Kind != database.ToolTypeKindMCP {
		return false
	}
	api.RespondError(w, http.StatusConflict, "this tool belongs to an MCP server; change or delete it on its connector")
	return true
}

// redactToolInstance replaces instance.Settings with a copy safe for API
// responses: SSH private keys stripped, secret settings masked. Every handler
// that returns a ToolInstance (directly or nested) must call this first.
// The secret keys come from the preloaded tool type's schema; without it the
// settings are dropped (fail closed), because a connector type can name its
// own secret fields.
func redactToolInstance(instance *database.ToolInstance) {
	if instance == nil {
		return
	}
	if instance.ToolType.ID == 0 {
		instance.Settings = nil
		return
	}
	instance.Settings = database.RedactToolSettings(instance.Settings, instance.ToolType.Schema)
}

// redactToolInstances applies redactToolInstance to every element in place.
func redactToolInstances(instances []database.ToolInstance) {
	for i := range instances {
		redactToolInstance(&instances[i])
	}
}

// handleSSHKeys handles GET/POST /api/tools/:id/ssh-keys
func (h *APIHandler) handleSSHKeys(w http.ResponseWriter, r *http.Request, toolID uint) {
	switch r.Method {
	case http.MethodGet:
		keys, err := h.toolService.GetSSHKeys(toolID)
		if err != nil {
			if containsString(err.Error(), "validation failed") {
				api.RespondError(w, http.StatusBadRequest, err.Error())
			} else {
				api.RespondError(w, http.StatusInternalServerError, "Failed to get SSH keys")
			}
			return
		}
		api.RespondJSON(w, http.StatusOK, keys)

	case http.MethodPost:
		var req api.CreateSSHKeyRequest
		if err := api.DecodeJSON(r, &req); err != nil {
			api.RespondError(w, http.StatusBadRequest, err.Error())
			return
		}

		if req.Name == "" {
			api.RespondError(w, http.StatusBadRequest, "name is required")
			return
		}
		if req.PrivateKey == "" {
			api.RespondError(w, http.StatusBadRequest, "private_key is required")
			return
		}

		key, err := h.toolService.AddSSHKey(toolID, req.Name, req.PrivateKey, req.IsDefault)
		if err != nil {
			if containsString(err.Error(), "already exists") {
				api.RespondError(w, http.StatusConflict, err.Error())
			} else if containsString(err.Error(), "validation failed") {
				api.RespondError(w, http.StatusBadRequest, err.Error())
			} else {
				api.RespondError(w, http.StatusInternalServerError, "Failed to add SSH key")
			}
			return
		}

		api.RespondJSON(w, http.StatusCreated, key)

	default:
		api.RespondError(w, http.StatusMethodNotAllowed, "Method not allowed")
	}
}

// handleSSHKeyByID handles PUT/DELETE /api/tools/:id/ssh-keys/:keyID
func (h *APIHandler) handleSSHKeyByID(w http.ResponseWriter, r *http.Request, toolID uint, keyID string) {
	switch r.Method {
	case http.MethodPut:
		var req api.UpdateSSHKeyRequest
		if err := api.DecodeJSON(r, &req); err != nil {
			api.RespondError(w, http.StatusBadRequest, err.Error())
			return
		}

		key, err := h.toolService.UpdateSSHKey(toolID, keyID, req.Name, req.IsDefault)
		if err != nil {
			if containsString(err.Error(), "validation failed") {
				api.RespondError(w, http.StatusBadRequest, err.Error())
			} else if containsString(err.Error(), "not found") {
				api.RespondError(w, http.StatusNotFound, err.Error())
			} else if containsString(err.Error(), "already exists") {
				api.RespondError(w, http.StatusConflict, err.Error())
			} else {
				api.RespondError(w, http.StatusInternalServerError, "Failed to update SSH key")
			}
			return
		}

		api.RespondJSON(w, http.StatusOK, key)

	case http.MethodDelete:
		if err := h.toolService.DeleteSSHKey(toolID, keyID); err != nil {
			if containsString(err.Error(), "validation failed") {
				api.RespondError(w, http.StatusBadRequest, err.Error())
			} else if containsString(err.Error(), "not found") {
				api.RespondError(w, http.StatusNotFound, err.Error())
			} else if containsString(err.Error(), "cannot delete") {
				api.RespondError(w, http.StatusConflict, err.Error())
			} else {
				api.RespondError(w, http.StatusInternalServerError, "Failed to delete SSH key")
			}
			return
		}
		api.RespondNoContent(w)

	default:
		api.RespondError(w, http.StatusMethodNotAllowed, "Method not allowed")
	}
}

// toolConflictMessage turns a unique-constraint error on a tool instance into
// a sentence for the UI instead of the raw database error.
func toolConflictMessage(err error) string {
	msg := err.Error()
	switch {
	case containsString(msg, "logical_name") || containsString(msg, "logical name"):
		return "A tool with this logical name already exists. Pick another name or edit the existing tool."
	case containsString(msg, "UNIQUE constraint") || containsString(msg, "duplicate key"):
		return "A tool with this name already exists. Pick another name or edit the existing tool."
	default:
		return msg // already a sentence from the service ("... already exists")
	}
}
