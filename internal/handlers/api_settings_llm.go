package handlers

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/akmatori/akmatori/internal/api"
	"github.com/akmatori/akmatori/internal/database"
)

// handleLLMSettings handles GET /api/settings/llm and POST /api/settings/llm.
func (h *APIHandler) handleLLMSettings(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		h.listLLMConfigs(w, r)
	case http.MethodPost:
		h.createLLMConfig(w, r)
	default:
		api.RespondError(w, http.StatusMethodNotAllowed, "Method not allowed")
	}
}

// handleLLMSettingsByID handles GET/PUT/DELETE /api/settings/llm/{id},
// PUT /api/settings/llm/{id}/activate and PUT/DELETE /api/settings/llm/{id}/fallback.
func (h *APIHandler) handleLLMSettingsByID(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path[len("/api/settings/llm/"):]
	parts := strings.Split(path, "/")

	id, err := strconv.ParseUint(parts[0], 10, 32)
	if err != nil {
		api.RespondError(w, http.StatusBadRequest, "Invalid config ID")
		return
	}

	// Handle /api/settings/llm/{id}/activate
	if len(parts) >= 2 && parts[1] == "activate" {
		if r.Method != http.MethodPut {
			api.RespondError(w, http.StatusMethodNotAllowed, "Method not allowed")
			return
		}
		h.activateLLMConfig(w, r, uint(id))
		return
	}

	// Handle /api/settings/llm/{id}/fallback
	if len(parts) >= 2 && parts[1] == "fallback" {
		switch r.Method {
		case http.MethodPut:
			h.setFallbackLLMConfig(w, r, uint(id))
		case http.MethodDelete:
			h.clearFallbackLLMConfig(w, r, uint(id))
		default:
			api.RespondError(w, http.StatusMethodNotAllowed, "Method not allowed")
		}
		return
	}

	switch r.Method {
	case http.MethodGet:
		h.getLLMConfig(w, r, uint(id))
	case http.MethodPut:
		h.updateLLMConfig(w, r, uint(id))
	case http.MethodDelete:
		h.deleteLLMConfig(w, r, uint(id))
	default:
		api.RespondError(w, http.StatusMethodNotAllowed, "Method not allowed")
	}
}

// listLLMConfigs returns all LLM configurations with the active config ID.
func (h *APIHandler) listLLMConfigs(w http.ResponseWriter, r *http.Request) {
	allSettings, err := database.GetAllLLMSettings()
	if err != nil {
		api.RespondError(w, http.StatusInternalServerError, "Failed to retrieve LLM settings")
		return
	}

	for _, s := range allSettings {
		if s.Provider == database.LLMProviderOpenAICodex {
			// is_configured and fallback_id below read the refreshed state.
			h.refreshCodexConnection(w, r)
			break
		}
	}
	configs := make([]map[string]interface{}, 0, len(allSettings))
	for _, s := range allSettings {
		configs = append(configs, llmConfigResponse(&s))
	}
	// Derive active_id from the same snapshot used for configs to avoid a
	// race where a concurrent create+activate between two queries could
	// return an active_id not present in configs.  The fallback priority
	// mirrors GetLLMSettings(): active → enabled → first row (lowest PK).
	var activeID uint
	if len(allSettings) > 0 {
		// Mirror GetLLMSettings() resolution: active → enabled → lowest PK.
		// GetAllLLMSettings() orders by (provider, name), but GetLLMSettings()
		// uses GORM First() which orders by primary key.  We must pick the
		// lowest-PK row in each category to match incident dispatch.
		var firstActive, firstEnabled *database.LLMSettings
		lowestPK := &allSettings[0]
		for i := range allSettings {
			s := &allSettings[i]
			if s.ID < lowestPK.ID {
				lowestPK = s
			}
			if s.Active && (firstActive == nil || s.ID < firstActive.ID) {
				firstActive = s
			}
			if s.Enabled && (firstEnabled == nil || s.ID < firstEnabled.ID) {
				firstEnabled = s
			}
		}
		pick := lowestPK
		if firstEnabled != nil {
			pick = firstEnabled
		}
		if firstActive != nil {
			pick = firstActive
		}
		activeID = pick.ID
	}

	// fallback_id mirrors GetFallbackLLMSettings(): the lowest-PK row marked
	// fallback that is not active and has the required settings.
	var fallbackID uint
	for i := range allSettings {
		s := &allSettings[i]
		if s.Fallback && !s.Active && s.IsConfigured() && (fallbackID == 0 || s.ID < fallbackID) {
			fallbackID = s.ID
		}
	}

	response := map[string]interface{}{
		"configs":     configs,
		"active_id":   activeID,
		"fallback_id": fallbackID,
	}
	api.RespondJSON(w, http.StatusOK, response)
}

// createLLMConfig creates a new LLM configuration.
func (h *APIHandler) createLLMConfig(w http.ResponseWriter, r *http.Request) {
	var req api.CreateLLMSettingsRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.RespondError(w, http.StatusBadRequest, err.Error())
		return
	}

	if req.Provider == "" {
		api.RespondError(w, http.StatusBadRequest, "provider is required")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		api.RespondError(w, http.StatusBadRequest, "name is required")
		return
	}
	if utf8.RuneCountInString(req.Name) > 100 {
		api.RespondError(w, http.StatusBadRequest, "name must be 100 characters or less")
		return
	}
	if !database.IsValidLLMProvider(req.Provider) {
		api.RespondError(w, http.StatusBadRequest, fmt.Sprintf("Invalid provider: %s. Valid options: %v", req.Provider, database.ValidLLMProviders()))
		return
	}
	isCodex := req.Provider == string(database.LLMProviderOpenAICodex)
	if isCodex {
		if req.APIKey != "" || req.BaseURL != "" || req.Temperature != nil || req.TopP != nil || req.TopK != nil || req.MaxTokens != nil {
			api.RespondError(w, http.StatusBadRequest, "Codex subscription uses ChatGPT sign-in, the Codex endpoint, and provider sampling defaults")
			return
		}
		req.Model = strings.TrimSpace(req.Model)
		if req.Model == "" {
			req.Model = database.CodexDefaultModel
		}
		if !database.IsValidCodexModel(req.Model) {
			api.RespondError(w, http.StatusBadRequest, codexModelError(req.Model))
			return
		}
	}
	if req.BaseURL != "" && !isValidURL(req.BaseURL) {
		api.RespondError(w, http.StatusBadRequest, "Invalid base_url: must be a valid HTTP or HTTPS URL")
		return
	}
	if req.ThinkingLevel != "" && !database.IsValidThinkingLevel(req.ThinkingLevel) {
		api.RespondError(w, http.StatusBadRequest, fmt.Sprintf("Invalid thinking_level: %s. Valid options: off, minimal, low, medium, high, xhigh, max", req.ThinkingLevel))
		return
	}

	if msg := database.ValidateSamplingParams(req.Temperature, req.TopP, req.TopK, req.MaxTokens); msg != "" {
		api.RespondError(w, http.StatusBadRequest, msg)
		return
	}

	thinkingLevel := database.ThinkingLevelMedium
	if req.ThinkingLevel != "" {
		thinkingLevel = database.ThinkingLevel(req.ThinkingLevel)
	}

	settings := &database.LLMSettings{
		Name:          req.Name,
		Provider:      database.LLMProvider(req.Provider),
		APIKey:        req.APIKey,
		Model:         req.Model,
		ThinkingLevel: thinkingLevel,
		BaseURL:       req.BaseURL,
		Enabled:       isCodex || req.APIKey != "",
		Temperature:   req.Temperature,
		TopP:          req.TopP,
		TopK:          req.TopK,
		MaxTokens:     req.MaxTokens,
	}

	if err := database.CreateLLMSettings(settings); err != nil {
		if containsString(err.Error(), "UNIQUE") || containsString(err.Error(), "duplicate key") || containsString(err.Error(), "unique") {
			api.RespondError(w, http.StatusConflict, fmt.Sprintf("A configuration with name %q already exists", req.Name))
			return
		}
		api.RespondError(w, http.StatusInternalServerError, "Failed to create LLM configuration")
		return
	}

	api.RespondJSON(w, http.StatusCreated, h.llmConfig(w, r, settings))
}

// getLLMConfig returns a single LLM configuration by ID.
func (h *APIHandler) getLLMConfig(w http.ResponseWriter, r *http.Request, id uint) {
	settings, err := database.GetLLMSettingsByID(id)
	if err != nil {
		api.RespondError(w, http.StatusNotFound, "LLM configuration not found")
		return
	}
	api.RespondJSON(w, http.StatusOK, h.llmConfig(w, r, settings))
}

// updateLLMConfig updates an existing LLM configuration by ID.
func (h *APIHandler) updateLLMConfig(w http.ResponseWriter, r *http.Request, id uint) {
	// Quick existence check (non-authoritative, just for early 404)
	existing, err := database.GetLLMSettingsByID(id)
	if err != nil {
		api.RespondError(w, http.StatusNotFound, "LLM configuration not found")
		return
	}

	var req api.UpdateLLMSettingsRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.RespondError(w, http.StatusBadRequest, err.Error())
		return
	}
	if existing.Provider == database.LLMProviderOpenAICodex {
		if req.APIKey != nil || (req.BaseURL != nil && *req.BaseURL != "") || req.Temperature.Value != nil || req.TopP.Value != nil || req.TopK.Value != nil || req.MaxTokens.Value != nil {
			api.RespondError(w, http.StatusBadRequest, "Codex subscription uses ChatGPT sign-in, the Codex endpoint, and provider sampling defaults")
			return
		}
		if req.Model != nil {
			*req.Model = strings.TrimSpace(*req.Model)
			if *req.Model == "" {
				api.RespondError(w, http.StatusBadRequest, database.ErrCodexModelRequired.Error())
				return
			}
			if !database.IsValidCodexModel(*req.Model) {
				api.RespondError(w, http.StatusBadRequest, codexModelError(*req.Model))
				return
			}
		}
	}

	if req.Name != nil {
		*req.Name = strings.TrimSpace(*req.Name)
		if *req.Name == "" {
			api.RespondError(w, http.StatusBadRequest, "name cannot be empty")
			return
		}
		if utf8.RuneCountInString(*req.Name) > 100 {
			api.RespondError(w, http.StatusBadRequest, "name must be 100 characters or less")
			return
		}
	}
	if req.BaseURL != nil && *req.BaseURL != "" && !isValidURL(*req.BaseURL) {
		api.RespondError(w, http.StatusBadRequest, "Invalid base_url: must be a valid HTTP or HTTPS URL")
		return
	}
	if req.ThinkingLevel != nil && !database.IsValidThinkingLevel(*req.ThinkingLevel) {
		api.RespondError(w, http.StatusBadRequest, fmt.Sprintf("Invalid thinking_level: %s. Valid options: off, minimal, low, medium, high, xhigh, max", *req.ThinkingLevel))
		return
	}
	if msg := database.ValidateSamplingParams(req.Temperature.Value, req.TopP.Value, req.TopK.Value, req.MaxTokens.Value); msg != "" {
		api.RespondError(w, http.StatusBadRequest, msg)
		return
	}

	updates := make(map[string]interface{})
	if req.Name != nil {
		updates["name"] = *req.Name
	}
	if req.APIKey != nil {
		updates["api_key"] = *req.APIKey
		updates["enabled"] = *req.APIKey != ""
	}
	if req.Model != nil {
		updates["model"] = *req.Model
	}
	if req.ThinkingLevel != nil {
		updates["thinking_level"] = *req.ThinkingLevel
	}
	if req.BaseURL != nil {
		updates["base_url"] = *req.BaseURL
	}
	// Typed nil pointers so GORM writes SQL NULL (clearing the override back to
	// "provider default") rather than skipping the column.
	if req.Temperature.Set {
		updates["temperature"] = req.Temperature.Value
	}
	if req.TopP.Set {
		updates["top_p"] = req.TopP.Value
	}
	if req.TopK.Set {
		updates["top_k"] = req.TopK.Value
	}
	if req.MaxTokens.Set {
		updates["max_tokens"] = req.MaxTokens.Value
	}

	if len(updates) == 0 {
		settings, err := database.GetLLMSettingsByID(id)
		if err != nil {
			api.RespondError(w, http.StatusInternalServerError, "Failed to retrieve configuration")
			return
		}
		api.RespondJSON(w, http.StatusOK, h.llmConfig(w, r, settings))
		return
	}

	// Atomic update with row lock — validates active+key invariant under lock
	settings, err := database.UpdateLLMSettings(id, updates)
	if err != nil {
		errMsg := err.Error()
		if containsString(errMsg, "not found") || containsString(errMsg, "record not found") {
			api.RespondError(w, http.StatusNotFound, "LLM configuration not found")
		} else if errors.Is(err, database.ErrFallbackKeyClear) {
			api.RespondError(w, http.StatusBadRequest, "Cannot clear the API key on the fallback configuration; remove it as fallback first")
		} else if errors.Is(err, database.ErrCustomBaseURLRequired) {
			api.RespondError(w, http.StatusBadRequest, "Cannot clear the base URL of a custom provider configuration while it is active or the fallback")
		} else if containsString(errMsg, "cannot clear") || containsString(errMsg, "active") {
			api.RespondError(w, http.StatusBadRequest, "Cannot clear the API key on the active configuration")
		} else if containsString(errMsg, "UNIQUE") || containsString(errMsg, "duplicate key") || containsString(errMsg, "unique") {
			msg := "A configuration with that name already exists"
			if req.Name != nil {
				msg = fmt.Sprintf("A configuration with name %q already exists", *req.Name)
			}
			api.RespondError(w, http.StatusConflict, msg)
		} else {
			api.RespondError(w, http.StatusInternalServerError, "Failed to update LLM configuration")
		}
		return
	}
	api.RespondJSON(w, http.StatusOK, h.llmConfig(w, r, settings))
}

// deleteLLMConfig deletes an LLM configuration by ID.
func (h *APIHandler) deleteLLMConfig(w http.ResponseWriter, _ *http.Request, id uint) {
	if err := database.DeleteLLMSettings(id); err != nil {
		if containsString(err.Error(), "not found") {
			api.RespondError(w, http.StatusNotFound, "LLM configuration not found")
		} else if containsString(err.Error(), "active") || containsString(err.Error(), "last") {
			api.RespondError(w, http.StatusBadRequest, err.Error())
		} else {
			api.RespondError(w, http.StatusInternalServerError, "Failed to delete LLM configuration")
		}
		return
	}

	api.RespondJSON(w, http.StatusOK, map[string]string{"message": "Configuration deleted"})
}

// activateLLMConfig sets an LLM configuration as the globally active one.
func (h *APIHandler) activateLLMConfig(w http.ResponseWriter, r *http.Request, id uint) {
	if !h.requireCodexConnection(w, r, id) {
		return
	}
	// Saved settings are validated inside the locked transaction.
	if err := database.SetActiveLLMConfig(id); err != nil {
		errMsg := err.Error()
		if containsString(errMsg, "not found") {
			api.RespondError(w, http.StatusNotFound, "LLM configuration not found")
		} else if errors.Is(err, database.ErrCodexModelRequired) || errors.Is(err, database.ErrCodexNotConnected) || errors.Is(err, database.ErrCustomBaseURLRequired) {
			api.RespondError(w, http.StatusBadRequest, err.Error())
		} else if containsString(errMsg, "cannot activate") || containsString(errMsg, "API key") {
			api.RespondError(w, http.StatusBadRequest, "Cannot activate a configuration without an API key")
		} else {
			api.RespondError(w, http.StatusInternalServerError, "Failed to activate configuration")
		}
		return
	}

	// Re-read to get updated active status
	settings, err := database.GetLLMSettingsByID(id)
	if err != nil {
		api.RespondError(w, http.StatusInternalServerError, "Failed to retrieve activated configuration")
		return
	}
	api.RespondJSON(w, http.StatusOK, h.llmConfig(w, r, settings))
}

// setFallbackLLMConfig marks a configuration as the fallback LLM: it answers
// when the active configuration fails with a transient provider error.
func (h *APIHandler) setFallbackLLMConfig(w http.ResponseWriter, r *http.Request, id uint) {
	if !h.requireCodexConnection(w, r, id) {
		return
	}
	if err := database.SetFallbackLLMConfig(id); err != nil {
		switch {
		case errors.Is(err, database.ErrFallbackIsActive), errors.Is(err, database.ErrFallbackNoAPIKey), errors.Is(err, database.ErrCodexModelRequired), errors.Is(err, database.ErrCodexNotConnected), errors.Is(err, database.ErrCustomBaseURLRequired):
			api.RespondError(w, http.StatusBadRequest, err.Error())
		case containsString(err.Error(), "not found"):
			api.RespondError(w, http.StatusNotFound, "LLM configuration not found")
		default:
			api.RespondError(w, http.StatusInternalServerError, "Failed to set fallback configuration")
		}
		return
	}
	settings, err := database.GetLLMSettingsByID(id)
	if err != nil {
		api.RespondError(w, http.StatusInternalServerError, "Failed to retrieve fallback configuration")
		return
	}
	api.RespondJSON(w, http.StatusOK, h.llmConfig(w, r, settings))
}

// clearFallbackLLMConfig removes the fallback flag from a configuration.
func (h *APIHandler) clearFallbackLLMConfig(w http.ResponseWriter, r *http.Request, id uint) {
	if err := database.ClearFallbackLLMConfig(id); err != nil {
		if containsString(err.Error(), "not found") {
			api.RespondError(w, http.StatusNotFound, "LLM configuration not found")
		} else {
			api.RespondError(w, http.StatusInternalServerError, "Failed to clear fallback configuration")
		}
		return
	}
	settings, err := database.GetLLMSettingsByID(id)
	if err != nil {
		api.RespondError(w, http.StatusInternalServerError, "Failed to retrieve configuration")
		return
	}
	api.RespondJSON(w, http.StatusOK, h.llmConfig(w, r, settings))
}

func (h *APIHandler) llmConfig(w http.ResponseWriter, r *http.Request, s *database.LLMSettings) map[string]interface{} {
	if s.Provider == database.LLMProviderOpenAICodex {
		h.refreshCodexConnection(w, r)
	}
	return llmConfigResponse(s)
}

func codexModelError(model string) string {
	return fmt.Sprintf("Unknown Codex subscription model %q. Valid options: %s", model, strings.Join(database.CodexModels(), ", "))
}

// llmConfigResponse builds a standard response map for an LLM config, masking the API key.
func llmConfigResponse(s *database.LLMSettings) map[string]interface{} {
	return map[string]interface{}{
		"id":               s.ID,
		"name":             s.Name,
		"provider":         s.Provider,
		"model":            s.Model,
		"thinking_level":   s.ThinkingLevel,
		"base_url":         s.BaseURL,
		"api_key":          maskToken(s.APIKey),
		"is_configured":    s.IsConfigured(),
		"model_in_catalog": database.ModelInCatalog(s.Provider, s.Model),
		"enabled":          s.Enabled,
		"active":           s.Active,
		"fallback":         s.Fallback,
		// null = unset = provider default; the UI renders these as blank fields.
		"temperature": s.Temperature,
		"top_p":       s.TopP,
		"top_k":       s.TopK,
		"max_tokens":  s.MaxTokens,
		"created_at":  s.CreatedAt,
		"updated_at":  s.UpdatedAt,
	}
}
