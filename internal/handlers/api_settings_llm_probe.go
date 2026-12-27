package handlers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/akmatori/akmatori/internal/api"
	"github.com/akmatori/akmatori/internal/database"
	"github.com/akmatori/akmatori/internal/services"
)

const (
	// llmTestProviderTimeout is the time the provider gets for its answer.
	llmTestProviderTimeout = 30 * time.Second
	// llmTestTimeout is the limit for the whole call. It is longer, so that
	// the worker reports a slow provider before the API stops waiting.
	llmTestTimeout = 35 * time.Second
)

// LLMTestResult is the outcome of one test request to an LLM provider.
// Message is written for the operator and never contains the API key.
type LLMTestResult struct {
	OK      bool   `json:"ok"`
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message"`
}

// handleLLMTest handles POST /api/settings/llm/test. It sends one small, paid
// request to the provider and saves nothing. A failed test is a 200 with
// ok=false; 4xx means that the test was not started.
func (h *APIHandler) handleLLMTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		api.RespondError(w, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}
	var req api.TestLLMSettingsRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.RespondError(w, http.StatusBadRequest, err.Error())
		return
	}

	settings := &database.LLMSettings{
		Provider:      database.LLMProvider(req.Provider),
		ThinkingLevel: database.ThinkingLevelMedium,
	}
	if req.ID != 0 {
		saved, err := database.GetLLMSettingsByID(req.ID)
		if err != nil {
			api.RespondError(w, http.StatusNotFound, "LLM configuration not found")
			return
		}
		settings = saved
	}
	if msg := applyLLMTestRequest(settings, &req); msg != "" {
		api.RespondError(w, http.StatusBadRequest, msg)
		return
	}

	// A new configuration is enabled by its key, as in createLLMConfig.
	settings.Enabled = true
	llm := services.BuildLLMSettingsForWorker(settings)
	if llm == nil {
		api.RespondError(w, http.StatusBadRequest, "The configuration is incomplete")
		return
	}

	result := h.testLLM(r.Context(), llm)
	slog.Info("LLM configuration tested", "provider", llm.Provider, "ok", result.OK, "reason", result.Reason)
	api.RespondJSON(w, http.StatusOK, result)
}

// applyLLMTestRequest puts the typed values over settings and checks the
// result. It returns the message for a 400, or "" when the test can start.
func applyLLMTestRequest(settings *database.LLMSettings, req *api.TestLLMSettingsRequest) string {
	if req.Provider != "" && req.Provider != string(settings.Provider) {
		return "The provider of a saved configuration cannot be changed"
	}
	// Saved configurations of retired providers still run, so they can be tested.
	if req.ID == 0 && !database.IsValidLLMProvider(string(settings.Provider)) {
		return fmt.Sprintf("Invalid provider: %s. Valid options: %v", settings.Provider, database.ValidLLMProviders())
	}
	if settings.Provider == database.LLMProviderOpenAICodex {
		return "A Codex subscription cannot be tested here. Check the ChatGPT connection status instead"
	}

	newKey := req.APIKey != nil && *req.APIKey != ""
	if req.BaseURL != nil && *req.BaseURL != settings.BaseURL {
		if !isValidURL(*req.BaseURL) {
			return "Invalid base_url: must be a valid HTTP or HTTPS URL"
		}
		// Same rule as the MCP server test: a stored secret stays on its host.
		if settings.APIKey != "" && !newKey && !services.SameMCPOrigin(settings.BaseURL, *req.BaseURL) {
			return "The base URL points to another host, so the saved API key is not sent to it. Enter the API key again to test"
		}
		settings.BaseURL = *req.BaseURL
	}
	if newKey {
		settings.APIKey = *req.APIKey
	}
	if req.Model != nil {
		settings.Model = *req.Model
	}
	if req.ThinkingLevel != nil && *req.ThinkingLevel != "" {
		if !database.IsValidThinkingLevel(*req.ThinkingLevel) {
			return fmt.Sprintf("Invalid thinking_level: %s", *req.ThinkingLevel)
		}
		settings.ThinkingLevel = database.ThinkingLevel(*req.ThinkingLevel)
	}
	if req.Temperature.Set {
		settings.Temperature = req.Temperature.Value
	}
	if req.TopP.Set {
		settings.TopP = req.TopP.Value
	}
	if req.TopK.Set {
		settings.TopK = req.TopK.Value
	}
	if req.MaxTokens.Set {
		settings.MaxTokens = req.MaxTokens.Value
	}
	if msg := database.ValidateSamplingParams(settings.Temperature, settings.TopP, settings.TopK, settings.MaxTokens); msg != "" {
		return msg
	}

	if settings.APIKey == "" {
		return "api_key is required"
	}
	if settings.Provider == database.LLMProviderCustom && strings.TrimSpace(settings.BaseURL) == "" {
		return database.ErrCustomBaseURLRequired.Error()
	}
	return ""
}

// testLLM runs the test on the agent worker, which makes the LLM calls of
// investigations, and turns a missing answer into a readable result too.
func (h *APIHandler) testLLM(ctx context.Context, llm *LLMSettingsForWorker) *LLMTestResult {
	err := ErrWorkerNotConnected
	var result *LLMTestResult
	if h.agentWSHandler != nil {
		result, err = h.agentWSHandler.TestLLM(ctx, llm)
	}
	switch {
	case err == nil:
		return result
	case errors.Is(err, context.DeadlineExceeded):
		return &LLMTestResult{Reason: "timeout", Message: "The agent worker did not answer in time. Check that it runs the same version as the API."}
	default:
		return &LLMTestResult{Reason: "worker_unavailable", Message: "The agent worker is not connected, so nothing was tested. Check that its container is running."}
	}
}

// TestLLM asks the worker for one minimal request with exactly this
// configuration: no fallback LLM, which would hide that this one fails.
func (h *AgentWSHandler) TestLLM(ctx context.Context, llm *LLMSettingsForWorker) (*LLMTestResult, error) {
	msg := AgentMessage{
		Type:          AgentMessageTypeLLMTestRequest,
		Provider:      llm.Provider,
		APIKey:        llm.APIKey,
		Model:         llm.Model,
		ThinkingLevel: llm.ThinkingLevel,
		BaseURL:       llm.BaseURL,
		TimeoutMs:     llmTestProviderTimeout.Milliseconds(),
	}
	applySamplingSettings(&msg, llm)
	if proxy, err := database.GetOrCreateProxySettings(); err == nil && proxy != nil {
		msg.ProxyConfig = &ProxyConfig{URL: proxy.ProxyURL, NoProxy: proxy.NoProxy, LLMEnabled: proxy.LLMEnabled}
	}

	ctx, cancel := context.WithTimeout(ctx, llmTestTimeout)
	defer cancel()
	resp, err := h.requestWorker(ctx, msg, llmTestTimeout)
	if err != nil {
		return nil, err
	}
	if err := workerResponseError(resp); err != nil {
		return nil, err
	}
	if resp.LLMTest == nil {
		return nil, errors.New("worker returned no test result")
	}
	// The worker removes the key already. This also covers other secrets in a
	// quoted error, such as the password in a proxy URL.
	result := *resp.LLMTest
	if len(llm.APIKey) >= 8 { // a placeholder key such as "x" would cut up the text
		result.Message = strings.ReplaceAll(result.Message, llm.APIKey, services.RedactedSecret)
	}
	result.Message, _ = services.RedactSecrets(result.Message)
	return &result, nil
}
