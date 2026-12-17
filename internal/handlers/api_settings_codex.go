package handlers

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/akmatori/akmatori/internal/api"
	"github.com/akmatori/akmatori/internal/database"
)

// CodexAuthStatus carries only sign-in state and the temporary device code.
// OAuth credentials stay in the agent worker's SDK credential store.
type CodexAuthStatus struct {
	Connected bool   `json:"connected"`
	Pending   bool   `json:"pending"`
	UserCode  string `json:"user_code,omitempty"`
	Error     string `json:"error,omitempty"`
}

func (h *APIHandler) handleCodexAuth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var action string
	switch r.Method {
	case http.MethodGet:
		action = "status"
	case http.MethodPost:
		action = "start"
	case http.MethodPatch:
		action = "cancel"
	case http.MethodDelete:
		action = "disconnect"
	default:
		w.Header().Set("Allow", "GET, POST, PATCH, DELETE")
		api.RespondError(w, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}

	status, err := h.requestCodexAuth(r.Context(), action)
	if err != nil {
		api.RespondError(w, http.StatusFailedDependency, "Codex sign-in is unavailable on the agent worker. Check that the worker is connected and up to date.")
		return
	}
	api.RespondJSON(w, http.StatusOK, status)
}

func (h *APIHandler) requestCodexAuth(ctx context.Context, action string) (*CodexAuthStatus, error) {
	if h.agentWSHandler == nil {
		return nil, ErrWorkerNotConnected
	}
	var proxy *ProxyConfig
	if action == "start" {
		if settings, err := database.GetOrCreateProxySettings(); err == nil && settings != nil {
			proxy = &ProxyConfig{
				URL:        settings.ProxyURL,
				NoProxy:    settings.NoProxy,
				LLMEnabled: settings.LLMEnabled,
			}
		}
	}
	return h.agentWSHandler.CodexAuth(ctx, action, proxy)
}

// codexAuthTimeout: status and start answer at once. Cancel and disconnect
// first wait on the worker for a pending device login to stop.
func codexAuthTimeout(action string) time.Duration {
	if action == "cancel" || action == "disconnect" {
		return 20 * time.Second
	}
	return 3 * time.Second
}

// CodexAuth sends one Codex sign-in action to the worker. Every answer
// updates the cached connection state that LLMSettings.IsConfigured reads.
func (h *AgentWSHandler) CodexAuth(ctx context.Context, action string, proxy *ProxyConfig) (*CodexAuthStatus, error) {
	msg := AgentMessage{Type: AgentMessageTypeCodexAuthRequest, CodexAuthAction: action, ProxyConfig: proxy}
	timeout := codexAuthTimeout(action)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	resp, err := h.requestWorker(ctx, msg, timeout)
	if err != nil {
		return nil, err
	}
	if err := workerResponseError(resp); err != nil {
		return nil, err
	}
	if resp.CodexAuth == nil {
		return nil, errors.New("worker returned no Codex sign-in state")
	}
	database.SetCodexConnected(resp.CodexAuth.Connected)
	return resp.CodexAuth, nil
}

// refreshCodexAuth learns the worker's Codex sign-in state after the worker
// connects, so Codex configs work again after an API restart. A worker
// without Codex support does not answer; the state then stays as it was.
func (h *AgentWSHandler) refreshCodexAuth() {
	if _, err := h.CodexAuth(context.Background(), "status", nil); err != nil {
		slog.Debug("could not read Codex sign-in state from the worker", "err", err)
	}
}

// refreshCodexConnection updates the cached Codex sign-in state when a Codex
// config is in the response, and marks the response as not cacheable.
func (h *APIHandler) refreshCodexConnection(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if _, err := h.requestCodexAuth(r.Context(), "status"); err != nil {
		// The worker cannot confirm the sign-in: do not use Codex until it can.
		database.SetCodexConnected(false)
	}
}

func (h *APIHandler) requireCodexConnection(w http.ResponseWriter, r *http.Request, id uint) bool {
	settings, err := database.GetLLMSettingsByID(id)
	if err != nil || settings.Provider != database.LLMProviderOpenAICodex {
		return true // The settings operation handles missing rows under lock.
	}
	status, err := h.requestCodexAuth(r.Context(), "status")
	if err != nil {
		api.RespondError(w, http.StatusFailedDependency, "Could not check Codex sign-in on the agent worker")
		return false
	}
	if !status.Connected {
		api.RespondError(w, http.StatusBadRequest, "Connect ChatGPT before selecting a Codex subscription configuration")
		return false
	}
	return true
}
