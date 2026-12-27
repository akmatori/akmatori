package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/akmatori/akmatori/internal/database"
	"github.com/gorilla/websocket"
)

const llmProbeKey = "right-key-1234567890"

// setupLLMProbeTest returns the API routes with a connected fake worker.
func setupLLMProbeTest(t *testing.T) (*http.ServeMux, *websocket.Conn, func()) {
	t.Helper()
	ws, conn, cleanup := setupOneshotTest(t)
	if err := database.DB.AutoMigrate(&database.LLMSettings{}); err != nil {
		cleanup()
		t.Fatalf("migrate: %v", err)
	}
	h := NewAPIHandler(nil, nil, nil, nil, nil, ws, nil, nil, nil, nil, nil)
	mux := http.NewServeMux()
	h.SetupRoutes(mux)
	return mux, conn, cleanup
}

// answerLLMTests lets the fake worker answer every test request with result.
// The test requests it got arrive on the returned channel. Other frames are
// skipped: a new worker is also asked for its Codex sign-in state when a Codex
// configuration exists by then.
func answerLLMTests(conn *websocket.Conn, result LLMTestResult) <-chan AgentMessage {
	frames := make(chan AgentMessage, 10)
	go func() {
		for {
			var msg AgentMessage
			if err := conn.ReadJSON(&msg); err != nil {
				return
			}
			if msg.Type != AgentMessageTypeLLMTestRequest {
				continue
			}
			frames <- msg
			reply := AgentMessage{Type: AgentMessageTypeLLMTestResponse, RequestID: msg.RequestID, LLMTest: &result}
			if err := conn.WriteJSON(reply); err != nil {
				return
			}
		}
	}()
	return frames
}

func postLLMTest(ctx context.Context, mux *http.ServeMux, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/settings/llm/test", strings.NewReader(body))
	mux.ServeHTTP(w, r.WithContext(ctx))
	return w
}

func decodeLLMTest(t *testing.T, w *httptest.ResponseRecorder) LLMTestResult {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("got %d, want 200: %s", w.Code, w.Body)
	}
	var result LLMTestResult
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return result
}

func seedProbeConfig(t *testing.T, row database.LLMSettings) uint {
	t.Helper()
	row.APIKey = llmProbeKey
	row.Enabled = true
	if err := database.DB.Create(&row).Error; err != nil {
		t.Fatalf("seed %s: %v", row.Name, err)
	}
	return row.ID
}

func TestLLMTest_SavedConfigWithTypedChanges(t *testing.T) {
	mux, conn, cleanup := setupLLMProbeTest(t)
	defer cleanup()
	temperature := 0.0
	id := seedProbeConfig(t, database.LLMSettings{
		Name: "Main", Provider: database.LLMProviderCustom, Model: "saved-model",
		BaseURL: "https://llm.example.com/v1", ThinkingLevel: database.ThinkingLevelHigh, Temperature: &temperature,
	})
	// The fallback must not answer for a configuration that fails.
	seedProbeConfig(t, database.LLMSettings{
		Name: "Backup", Provider: database.LLMProviderOpenAI, Model: "backup-model", Fallback: true,
	})
	if err := database.DB.Create(&database.ProxySettings{ProxyURL: "http://proxy:3128", NoProxy: "localhost", LLMEnabled: true}).Error; err != nil {
		t.Fatal(err)
	}
	frames := answerLLMTests(conn, LLMTestResult{OK: true, Message: "works"})

	body := fmt.Sprintf(`{"id":%d,"model":"typed-model","base_url":"https://llm.example.com/v2"}`, id)
	if result := decodeLLMTest(t, postLLMTest(context.Background(), mux, body)); !result.OK || result.Message != "works" {
		t.Fatalf("unexpected result: %+v", result)
	}

	frame := <-frames
	if frame.Type != AgentMessageTypeLLMTestRequest || frame.Provider != "custom" || frame.APIKey != llmProbeKey ||
		frame.Model != "typed-model" || frame.BaseURL != "https://llm.example.com/v2" || frame.ThinkingLevel != "high" {
		t.Errorf("unexpected frame: %+v", frame)
	}
	if frame.Temperature == nil || *frame.Temperature != 0 {
		t.Errorf("temperature: got %v, want 0", frame.Temperature)
	}
	if frame.TimeoutMs != 30000 {
		t.Errorf("timeout_ms: got %d, want 30000", frame.TimeoutMs)
	}
	if frame.FallbackLLM != nil {
		t.Errorf("the fallback LLM must not be sent: %+v", frame.FallbackLLM)
	}
	if p := frame.ProxyConfig; p == nil || p.URL != "http://proxy:3128" || p.NoProxy != "localhost" || !p.LLMEnabled {
		t.Errorf("proxy_config: got %+v", p)
	}

	saved, err := database.GetLLMSettingsByID(id)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Model != "saved-model" || saved.BaseURL != "https://llm.example.com/v1" {
		t.Errorf("a test must not save anything: %+v", saved)
	}
}

func TestLLMTest_RetiredProvider(t *testing.T) {
	mux, conn, cleanup := setupLLMProbeTest(t)
	defer cleanup()
	id := seedProbeConfig(t, database.LLMSettings{Name: "Old", Provider: database.LLMProviderNvidiaNIM, Model: "m"})
	answerLLMTests(conn, LLMTestResult{OK: true, Message: "works"})
	if result := decodeLLMTest(t, postLLMTest(context.Background(), mux, fmt.Sprintf(`{"id":%d}`, id))); !result.OK {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestLLMTest_UnsavedConfig(t *testing.T) {
	mux, conn, cleanup := setupLLMProbeTest(t)
	defer cleanup()
	frames := answerLLMTests(conn, LLMTestResult{Reason: "invalid_key", Message: "wrong key"})

	w := postLLMTest(context.Background(), mux, `{"provider":"openai","api_key":"typed-key-123","model":"gpt-x"}`)
	if result := decodeLLMTest(t, w); result.OK || result.Reason != "invalid_key" || result.Message != "wrong key" {
		t.Fatalf("unexpected result: %+v", result)
	}
	if frame := <-frames; frame.Provider != "openai" || frame.APIKey != "typed-key-123" || frame.Model != "gpt-x" || frame.ThinkingLevel != "medium" {
		t.Errorf("unexpected frame: %+v", frame)
	}
	var count int64
	if err := database.DB.Model(&database.LLMSettings{}).Count(&count).Error; err != nil || count != 0 {
		t.Errorf("a test must not save anything: %d rows (%v)", count, err)
	}
}

func TestLLMTest_NotStarted(t *testing.T) {
	mux, conn, cleanup := setupLLMProbeTest(t)
	defer cleanup()
	custom := seedProbeConfig(t, database.LLMSettings{
		Name: "Custom", Provider: database.LLMProviderCustom, Model: "m", BaseURL: "https://llm.example.com/v1",
	})
	codex := seedProbeConfig(t, database.LLMSettings{Name: "Codex", Provider: database.LLMProviderOpenAICodex, Model: "m"})
	frames := answerLLMTests(conn, LLMTestResult{OK: true})

	tests := []struct {
		name, body string
		wantCode   int
		wantText   string
	}{
		{"unknown id", `{"id":999}`, http.StatusNotFound, "not found"},
		{"no provider", `{"api_key":"k"}`, http.StatusBadRequest, "Invalid provider"},
		{"other provider than saved", fmt.Sprintf(`{"id":%d,"provider":"openai"}`, custom), http.StatusBadRequest, "cannot be changed"},
		{"no key", `{"provider":"openai","model":"m"}`, http.StatusBadRequest, "api_key is required"},
		{"custom without address", `{"provider":"custom","api_key":"k","model":"m"}`, http.StatusBadRequest, "requires a base URL"},
		{"bad address", `{"provider":"custom","api_key":"k","base_url":"ftp://x"}`, http.StatusBadRequest, "Invalid base_url"},
		{"bad thinking level", `{"provider":"openai","api_key":"k","thinking_level":"huge"}`, http.StatusBadRequest, "Invalid thinking_level"},
		{"bad sampling", `{"provider":"openai","api_key":"k","temperature":9}`, http.StatusBadRequest, "temperature must be"},
		{"saved Codex", fmt.Sprintf(`{"id":%d}`, codex), http.StatusBadRequest, "Codex subscription cannot be tested"},
		{"typed Codex", `{"provider":"openai-codex"}`, http.StatusBadRequest, "Codex subscription cannot be tested"},
		// The saved key must not go to a host it was not saved for.
		{"other host with the saved key", fmt.Sprintf(`{"id":%d,"base_url":"https://other.example.com/v1"}`, custom), http.StatusBadRequest, "Enter the API key again"},
		{"other scheme with the saved key", fmt.Sprintf(`{"id":%d,"base_url":"http://llm.example.com/v1"}`, custom), http.StatusBadRequest, "Enter the API key again"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := postLLMTest(context.Background(), mux, tt.body)
			if w.Code != tt.wantCode || !strings.Contains(w.Body.String(), tt.wantText) {
				t.Errorf("got %d %s, want %d with %q", w.Code, w.Body, tt.wantCode, tt.wantText)
			}
			if strings.Contains(w.Body.String(), llmProbeKey) {
				t.Errorf("the API key is in the answer: %s", w.Body)
			}
		})
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/settings/llm/test", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: got %d, want 405", w.Code)
	}

	// With the key typed again, the other host is fine. This is also the
	// first request that reaches the worker.
	body := fmt.Sprintf(`{"id":%d,"base_url":"https://other.example.com/v1","api_key":"typed-key-123"}`, custom)
	if result := decodeLLMTest(t, postLLMTest(context.Background(), mux, body)); !result.OK {
		t.Errorf("unexpected result: %+v", result)
	}
	if frame := <-frames; frame.BaseURL != "https://other.example.com/v1" || frame.APIKey != "typed-key-123" {
		t.Errorf("unexpected frame: %+v", frame)
	}
}

func TestLLMTest_WorkerDoesNotAnswer(t *testing.T) {
	mux, _, cleanup := setupLLMProbeTest(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	result := decodeLLMTest(t, postLLMTest(ctx, mux, `{"provider":"openai","api_key":"typed-key-123","model":"m"}`))
	if result.OK || result.Reason != "timeout" || result.Message == "" {
		t.Errorf("unexpected result: %+v", result)
	}
}

// Without a worker nothing can be tested, but a configuration can be changed.
func TestLLMTest_NoWorkerDoesNotBlockSaving(t *testing.T) {
	h := setupLLMHandlerTest(t)
	mux := http.NewServeMux()
	h.SetupRoutes(mux)
	cfg := seedLLMConfig(t, "Main", database.LLMProviderOpenAI, true)

	result := decodeLLMTest(t, postLLMTest(context.Background(), mux, fmt.Sprintf(`{"id":%d}`, cfg.ID)))
	if result.OK || result.Reason != "worker_unavailable" || result.Message == "" {
		t.Errorf("unexpected result: %+v", result)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodPut, fmt.Sprintf("/api/settings/llm/%d", cfg.ID), strings.NewReader(`{"api_key":"untested-key"}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("save without a test: got %d: %s", w.Code, w.Body)
	}
	if saved, err := database.GetLLMSettingsByID(cfg.ID); err != nil || saved.APIKey != "untested-key" {
		t.Errorf("the key was not saved: %v", err)
	}
}

func TestLLMTest_KeyIsInNoAnswerAndNoLogLine(t *testing.T) {
	mux, conn, cleanup := setupLLMProbeTest(t)
	cleaned := false
	defer func() {
		if !cleaned {
			cleanup()
		}
	}()
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(previous)

	// A worker that failed to remove the secrets from the provider's text.
	answerLLMTests(conn, LLMTestResult{
		Reason:  "provider_error",
		Message: "refused " + llmProbeKey + " via http://user:proxy-password@proxy:3128",
	})
	w := postLLMTest(context.Background(), mux, `{"provider":"openai","api_key":"`+llmProbeKey+`","model":"m"}`)
	if result := decodeLLMTest(t, w); !strings.HasPrefix(result.Message, "refused [REDACTED_SECRET] via") {
		t.Errorf("unexpected message: %q", result.Message)
	}
	cleanup() // waits for the connection's goroutine, which logs too
	cleaned = true

	if !strings.Contains(logs.String(), "LLM configuration tested") {
		t.Errorf("the test is not logged: %s", logs.String())
	}
	for _, secret := range []string{llmProbeKey, "proxy-password"} {
		if strings.Contains(w.Body.String(), secret) {
			t.Errorf("%q is in the answer: %s", secret, w.Body)
		}
		if strings.Contains(logs.String(), secret) {
			t.Errorf("%q is in the log: %s", secret, logs.String())
		}
	}
}
