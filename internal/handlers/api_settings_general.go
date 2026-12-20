package handlers

import (
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/akmatori/akmatori/internal/api"
	"github.com/akmatori/akmatori/internal/database"
	"github.com/akmatori/akmatori/internal/services"
)

const defaultAlertMonitorWindowMinutes = 60

// maxAlertCorrelationPromptBytes caps the correlator rules text. The rules
// ride every correlation call next to up to 25 candidates, so an unbounded
// prompt would make each alert slower and costlier.
const maxAlertCorrelationPromptBytes = 8000

// maxEventClassificationPromptBytes caps the event classification rules text,
// which rides every classification call.
const maxEventClassificationPromptBytes = 8000

// Bounds for incident_auto_close_minutes. The floor is one hour: anything
// shorter would race normal investigation turnaround and close incidents under
// an operator. The ceiling is 90 days, past which the setting is effectively
// "never" and the operator should turn the gate off instead.
const (
	minIncidentAutoCloseMinutes = 60
	maxIncidentAutoCloseMinutes = 90 * 24 * 60
)

// applyGeneralSettingsDefaults fills nil alert config pointers with effective
// code defaults so the GET response never contains null. It modifies the struct
// in-place; callers must not persist the result back to the DB.
func applyGeneralSettingsDefaults(s *database.GeneralSettings) {
	if s.AlertCorrelationEnabled == nil {
		v := true
		s.AlertCorrelationEnabled = &v
	}
	if s.AlertMonitorWindowMinutes == nil {
		v := defaultAlertMonitorWindowMinutes
		s.AlertMonitorWindowMinutes = &v
	}
	// An empty prompt means "use the built-in rules"; the default text rides
	// along so the UI can show it and offer a reset.
	if s.AlertCorrelationPrompt == nil {
		v := ""
		s.AlertCorrelationPrompt = &v
	}
	s.AlertCorrelationPromptDefault = services.DefaultCorrelationRules
	if s.EventClassificationEnabled == nil {
		v := true
		s.EventClassificationEnabled = &v
	}
	if s.EventClassificationPrompt == nil {
		v := ""
		s.EventClassificationPrompt = &v
	}
	s.EventClassificationPromptDefault = services.DefaultEventClassificationRules
	if s.IncidentMergeEnabled == nil {
		v := false
		s.IncidentMergeEnabled = &v
	}
	// Note the inverted default: the stale-close gate is on unless explicitly
	// disabled. See GeneralSettings.IncidentAutoCloseEnabled.
	if s.IncidentAutoCloseEnabled == nil {
		v := true
		s.IncidentAutoCloseEnabled = &v
	}
	if s.IncidentAutoCloseMinutes == nil {
		v := database.DefaultIncidentAutoCloseMinutes
		s.IncidentAutoCloseMinutes = &v
	}
	if s.MemoryGenerationEnabled == nil {
		v := true
		s.MemoryGenerationEnabled = &v
	}
	// The effective policy: a kind that is never auto-approved is not shown,
	// also when the stored row has it.
	s.ProposalAutoApproveKinds = s.GetProposalAutoApproveKinds()
	if s.ProposalAutoApproveKinds == nil {
		s.ProposalAutoApproveKinds = database.StringList{}
	}
}

// validateAutoApproveKinds refuses a kind that always needs an operator.
func validateAutoApproveKinds(field string, kinds []string) error {
	allowed := database.AutoApprovableProposalKinds()
	for _, kind := range kinds {
		if !slices.Contains(allowed, kind) {
			return fmt.Errorf("%s: %q cannot be auto-approved (allowed: %s)", field, kind, strings.Join(allowed, ", "))
		}
	}
	return nil
}

// handleGeneralSettings handles GET/PUT /api/settings/general
func (h *APIHandler) handleGeneralSettings(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		settings, err := database.GetOrCreateGeneralSettings()
		if err != nil {
			api.RespondError(w, http.StatusInternalServerError, "Failed to get general settings")
			return
		}
		// Hydrate nil alert config fields with effective defaults so the
		// frontend always receives non-null values and can display them
		// without null guards. The defaults are NOT persisted to the DB.
		applyGeneralSettingsDefaults(settings)
		api.RespondJSON(w, http.StatusOK, settings)

	case http.MethodPut:
		var req api.UpdateGeneralSettingsRequest
		if err := api.DecodeJSON(r, &req); err != nil {
			api.RespondError(w, http.StatusBadRequest, err.Error())
			return
		}

		// The save writes the whole row: without the lock a concurrent PUT of
		// another field could restore an auto-approve kind just turned off.
		h.generalSettingsMu.Lock()
		defer h.generalSettingsMu.Unlock()

		settings, err := database.GetOrCreateGeneralSettings()
		if err != nil {
			api.RespondError(w, http.StatusInternalServerError, "Failed to get general settings")
			return
		}

		if req.BaseURL != nil {
			if *req.BaseURL != "" && !isValidURL(*req.BaseURL) {
				api.RespondError(w, http.StatusBadRequest, "Invalid base_url: must be a valid HTTP or HTTPS URL")
				return
			}
			settings.BaseURL = *req.BaseURL
		}
		if req.AlertCorrelationEnabled != nil {
			settings.AlertCorrelationEnabled = req.AlertCorrelationEnabled
		}
		if req.AlertMonitorWindowMinutes != nil {
			if *req.AlertMonitorWindowMinutes < 1 || *req.AlertMonitorWindowMinutes > 10080 {
				api.RespondError(w, http.StatusBadRequest, "alert_monitor_window_minutes must be between 1 and 10080")
				return
			}
			settings.AlertMonitorWindowMinutes = req.AlertMonitorWindowMinutes
		}
		if req.AlertCorrelationPrompt != nil {
			prompt := strings.TrimSpace(*req.AlertCorrelationPrompt)
			if len(prompt) > maxAlertCorrelationPromptBytes {
				api.RespondError(w, http.StatusBadRequest,
					fmt.Sprintf("alert_correlation_prompt must be at most %d bytes", maxAlertCorrelationPromptBytes))
				return
			}
			// Store nil for the default text too, so this install keeps
			// following the built-in rules when they improve.
			if prompt == "" || prompt == strings.TrimSpace(services.DefaultCorrelationRules) {
				settings.AlertCorrelationPrompt = nil
			} else {
				settings.AlertCorrelationPrompt = &prompt
			}
		}
		if req.EventClassificationEnabled != nil {
			settings.EventClassificationEnabled = req.EventClassificationEnabled
		}
		if req.EventClassificationPrompt != nil {
			prompt := strings.TrimSpace(*req.EventClassificationPrompt)
			if len(prompt) > maxEventClassificationPromptBytes {
				api.RespondError(w, http.StatusBadRequest,
					fmt.Sprintf("event_classification_prompt must be at most %d bytes", maxEventClassificationPromptBytes))
				return
			}
			if prompt == "" || prompt == strings.TrimSpace(services.DefaultEventClassificationRules) {
				settings.EventClassificationPrompt = nil
			} else {
				settings.EventClassificationPrompt = &prompt
			}
		}
		if req.IncidentMergeEnabled != nil {
			settings.IncidentMergeEnabled = req.IncidentMergeEnabled
		}
		if req.IncidentAutoCloseEnabled != nil {
			settings.IncidentAutoCloseEnabled = req.IncidentAutoCloseEnabled
		}
		if req.IncidentAutoCloseMinutes != nil {
			if *req.IncidentAutoCloseMinutes < minIncidentAutoCloseMinutes ||
				*req.IncidentAutoCloseMinutes > maxIncidentAutoCloseMinutes {
				api.RespondError(w, http.StatusBadRequest,
					"incident_auto_close_minutes must be between 60 and 129600")
				return
			}
			settings.IncidentAutoCloseMinutes = req.IncidentAutoCloseMinutes
		}
		memoryGenerationChanged := false
		if req.MemoryGenerationEnabled != nil {
			memoryGenerationChanged = *req.MemoryGenerationEnabled != settings.GetMemoryGenerationEnabled()
			settings.MemoryGenerationEnabled = req.MemoryGenerationEnabled
		}
		if req.ProposalAutoApproveKinds != nil || len(req.ProposalAutoApproveChanges) > 0 {
			kinds := []string(settings.ProposalAutoApproveKinds)
			if req.ProposalAutoApproveKinds != nil {
				kinds = *req.ProposalAutoApproveKinds
				if err := validateAutoApproveKinds("proposal_auto_approve_kinds", kinds); err != nil {
					api.RespondError(w, http.StatusBadRequest, err.Error())
					return
				}
			}
			changed := slices.Sorted(maps.Keys(req.ProposalAutoApproveChanges))
			if err := validateAutoApproveKinds("proposal_auto_approve_changes", changed); err != nil {
				api.RespondError(w, http.StatusBadRequest, err.Error())
				return
			}
			// Stored without duplicates, in the canonical order; none is nil.
			var next database.StringList
			for _, kind := range database.AutoApprovableProposalKinds() {
				on, ok := req.ProposalAutoApproveChanges[kind]
				if !ok {
					on = slices.Contains(kinds, kind)
				}
				if on {
					next = append(next, kind)
				}
			}
			settings.ProposalAutoApproveKinds = next
		}

		if err := database.UpdateGeneralSettings(settings); err != nil {
			api.RespondError(w, http.StatusInternalServerError, "Failed to update general settings")
			return
		}
		if memoryGenerationChanged && h.skillService != nil {
			// SKILL.md embeds the memory.write instructions; AGENTS.md is
			// rendered per run and picks up the change by itself.
			go func() {
				if err := h.skillService.RegenerateAllSkillMds(); err != nil {
					slog.Warn("regenerate SKILL.md after memory generation change", "err", err)
				}
			}()
		}

		applyGeneralSettingsDefaults(settings)
		api.RespondJSON(w, http.StatusOK, settings)

	default:
		api.RespondError(w, http.StatusMethodNotAllowed, "Method not allowed")
	}
}
