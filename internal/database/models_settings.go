package database

import (
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

// SlackSettings stores Slack integration configuration.
//
// AlertsChannel is retained on the model so the one-time channels migration
// (see internal/database/channels_migration.go) can read the legacy value when
// upgrading from a pre-Integration release. No production code path reads
// AlertsChannel; routing now goes through the channels table. The
// slack_settings table drop is deferred to a follow-up release.
type SlackSettings struct {
	ID            uint      `gorm:"primaryKey" json:"id"`
	BotToken      string    `gorm:"type:text" json:"bot_token"`
	SigningSecret string    `gorm:"type:text" json:"signing_secret"`
	AppToken      string    `gorm:"type:text" json:"app_token"`
	AlertsChannel string    `gorm:"type:varchar(255)" json:"alerts_channel"` // Deprecated: migrated into channels.
	Enabled       bool      `gorm:"default:false" json:"enabled"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// IsConfigured returns true if all required Slack tokens are set
func (s *SlackSettings) IsConfigured() bool {
	return s.BotToken != "" && s.SigningSecret != "" && s.AppToken != ""
}

// IsActive returns true if Slack is enabled and configured
func (s *SlackSettings) IsActive() bool {
	return s.Enabled && s.IsConfigured()
}

func (SlackSettings) TableName() string {
	return "slack_settings"
}

// LLMProvider represents the LLM provider
type LLMProvider string

const (
	LLMProviderOpenAI      LLMProvider = "openai"
	LLMProviderOpenAICodex LLMProvider = "openai-codex"
	LLMProviderAnthropic   LLMProvider = "anthropic"
	LLMProviderGoogle      LLMProvider = "google"
	LLMProviderOpenRouter  LLMProvider = "openrouter"
	LLMProviderCustom      LLMProvider = "custom"
	LLMProviderNvidiaNIM   LLMProvider = "nvidia"
	LLMProviderMiniMax     LLMProvider = "minimax"
	LLMProviderAntLing     LLMProvider = "ant-ling"
)

// ValidLLMProviders returns the providers a new LLM config can use.
func ValidLLMProviders() []LLMProvider {
	return []LLMProvider{
		LLMProviderOpenAI,
		LLMProviderOpenAICodex,
		LLMProviderAnthropic,
		LLMProviderGoogle,
		LLMProviderOpenRouter,
		LLMProviderCustom,
	}
}

// RetiredLLMProviders are no longer accepted for new configs and are not
// seeded. Existing configs that use them (with an API key) keep working.
func RetiredLLMProviders() []LLMProvider {
	return []LLMProvider{
		LLMProviderNvidiaNIM,
		LLMProviderMiniMax,
		LLMProviderAntLing,
	}
}

// ProviderDisplayName returns the human-readable display name for a provider.
func ProviderDisplayName(p LLMProvider) string {
	switch p {
	case LLMProviderOpenAI:
		return "OpenAI"
	case LLMProviderOpenAICodex:
		return "Codex Subscription"
	case LLMProviderAnthropic:
		return "Anthropic"
	case LLMProviderGoogle:
		return "Google"
	case LLMProviderOpenRouter:
		return "OpenRouter"
	case LLMProviderCustom:
		return "Custom"
	case LLMProviderNvidiaNIM:
		return "NVIDIA NIM"
	case LLMProviderMiniMax:
		return "MiniMax"
	case LLMProviderAntLing:
		return "Ant Ling"
	default:
		return string(p)
	}
}

// IsValidLLMProvider reports whether a new config can use this provider.
func IsValidLLMProvider(provider string) bool {
	for _, p := range ValidLLMProviders() {
		if string(p) == provider {
			return true
		}
	}
	return false
}

// ThinkingLevel represents the thinking/reasoning level for the LLM
type ThinkingLevel string

const (
	ThinkingLevelOff     ThinkingLevel = "off"
	ThinkingLevelMinimal ThinkingLevel = "minimal"
	ThinkingLevelLow     ThinkingLevel = "low"
	ThinkingLevelMedium  ThinkingLevel = "medium"
	ThinkingLevelHigh    ThinkingLevel = "high"
	ThinkingLevelXHigh   ThinkingLevel = "xhigh"
	ThinkingLevelMax     ThinkingLevel = "max"
)

// ValidThinkingLevels returns all valid thinking level values
func ValidThinkingLevels() []ThinkingLevel {
	return []ThinkingLevel{
		ThinkingLevelOff,
		ThinkingLevelMinimal,
		ThinkingLevelLow,
		ThinkingLevelMedium,
		ThinkingLevelHigh,
		ThinkingLevelXHigh,
		ThinkingLevelMax,
	}
}

// IsValidThinkingLevel checks if a thinking level string is valid
func IsValidThinkingLevel(level string) bool {
	for _, l := range ValidThinkingLevels() {
		if string(l) == level {
			return true
		}
	}
	return false
}

// LLMSettings stores LLM configuration.
// Multiple configurations can exist per provider (e.g., two OpenAI setups with different models/keys).
// The Active field indicates which configuration is globally selected for use.
type LLMSettings struct {
	ID            uint          `gorm:"primaryKey" json:"id"`
	Name          string        `gorm:"type:varchar(100);uniqueIndex;not null" json:"name"`
	Provider      LLMProvider   `gorm:"type:varchar(50);index;not null" json:"provider"`
	APIKey        string        `gorm:"type:text" json:"api_key"`
	Model         string        `gorm:"type:varchar(100)" json:"model"`
	ThinkingLevel ThinkingLevel `gorm:"type:varchar(50);default:'medium'" json:"thinking_level"`
	BaseURL       string        `gorm:"type:text" json:"base_url"`
	Enabled       bool          `gorm:"default:false" json:"enabled"`
	Active        bool          `gorm:"default:false" json:"active"`
	// Fallback marks the config used when the active one fails with a
	// transient provider error (5xx, connection refused, timeout). At most
	// one row has it, and never the active row (SetFallbackLLMConfig and
	// SetActiveLLMConfig keep both rules).
	Fallback bool `gorm:"default:false" json:"fallback"`

	// Sampling overrides. NULL means "send nothing and let the provider pick",
	// which is the historical behaviour — neither Akmatori nor pi-mono sets any
	// of these unless an operator opts in, so an unconfigured model still runs
	// at the provider default. Pointers (not zero values) because 0 is a
	// meaningful setting for Temperature/TopP.
	Temperature *float64 `gorm:"default:null" json:"temperature"`
	TopP        *float64 `gorm:"default:null" json:"top_p"`
	TopK        *int     `gorm:"default:null" json:"top_k"`
	MaxTokens   *int     `gorm:"default:null" json:"max_tokens"`

	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Sampling parameter bounds. Deliberately permissive supersets of what any one
// provider accepts — a provider that rejects a value in range surfaces its own
// error rather than Akmatori guessing per-provider limits.
const (
	SamplingTemperatureMin = 0.0
	SamplingTemperatureMax = 2.0
	SamplingTopPMin        = 0.0
	SamplingTopPMax        = 1.0
	SamplingTopKMin        = 1
	SamplingTopKMax        = 1000
	SamplingMaxTokensMin   = 1
	SamplingMaxTokensMax   = 1000000
)

// ValidateSamplingParams checks any supplied sampling override against its
// allowed range. nil values are "unset" and always valid. Returns a
// human-readable message describing the first violation, or "" when valid.
func ValidateSamplingParams(temperature, topP *float64, topK, maxTokens *int) string {
	if temperature != nil && (*temperature < SamplingTemperatureMin || *temperature > SamplingTemperatureMax) {
		return fmt.Sprintf("temperature must be between %g and %g", SamplingTemperatureMin, SamplingTemperatureMax)
	}
	if topP != nil && (*topP < SamplingTopPMin || *topP > SamplingTopPMax) {
		return fmt.Sprintf("top_p must be between %g and %g", SamplingTopPMin, SamplingTopPMax)
	}
	if topK != nil && (*topK < SamplingTopKMin || *topK > SamplingTopKMax) {
		return fmt.Sprintf("top_k must be between %d and %d", SamplingTopKMin, SamplingTopKMax)
	}
	if maxTokens != nil && (*maxTokens < SamplingMaxTokensMin || *maxTokens > SamplingMaxTokensMax) {
		return fmt.Sprintf("max_tokens must be between %d and %d", SamplingMaxTokensMin, SamplingMaxTokensMax)
	}
	return ""
}

// CodexDefaultModel is the model a new Codex config gets when none is sent.
const CodexDefaultModel = "gpt-6.1-sol"

// IsValidCodexModel reports whether the worker can run this Codex model: it
// is in pi's `openai-codex` catalog (model_catalog.json). A Codex model needs
// the catalog spec; there is no synthesized fallback for it.
func IsValidCodexModel(model string) bool {
	loadCatalog()
	for _, m := range catalog.Providers[string(LLMProviderOpenAICodex)] {
		if m.ID == model {
			return true
		}
	}
	return false
}

// CodexModels returns the supported Codex subscription model ids.
func CodexModels() []string { return catalogModelIDs(LLMProviderOpenAICodex) }

// codexConnected caches whether the agent worker holds a ChatGPT sign-in.
// The credentials live only on the worker; the API learns the state from
// every Codex sign-in reply (see handlers.AgentWSHandler.RefreshCodexAuth).
// It starts false, so a Codex config counts as not configured until the
// worker confirms the sign-in, and callers use their deterministic fallbacks.
var codexConnected atomic.Bool

// SetCodexConnected records the worker's Codex sign-in state.
func SetCodexConnected(connected bool) { codexConnected.Store(connected) }

// CodexConnected reports the last known Codex sign-in state.
func CodexConnected() bool { return codexConnected.Load() }

// IsConfigured reports whether the config can be used now: an API key, or
// for Codex a model and a connected ChatGPT account on the worker. A custom
// endpoint also needs its base URL: pi has no catalog URL for it, so the
// worker refuses to guess one.
func (l *LLMSettings) IsConfigured() bool {
	if l.Provider == LLMProviderOpenAICodex {
		return l.Model != "" && CodexConnected()
	}
	if l.Provider == LLMProviderCustom && strings.TrimSpace(l.BaseURL) == "" {
		return false
	}
	return l.APIKey != ""
}

// IsActive returns true if the LLM settings are enabled and configured
func (l *LLMSettings) IsActive() bool {
	return l.Enabled && l.IsConfigured()
}

func (LLMSettings) TableName() string {
	return "llm_settings"
}

// ProxySettings stores HTTP proxy configuration with per-service toggles
type ProxySettings struct {
	ID                     uint      `gorm:"primaryKey" json:"id"`
	ProxyURL               string    `gorm:"type:text" json:"proxy_url"`                                // HTTP/HTTPS proxy URL
	NoProxy                string    `gorm:"type:text" json:"no_proxy"`                                 // Comma-separated hosts to bypass proxy
	LLMEnabled             bool      `gorm:"column:llm_enabled;default:true" json:"llm_enabled"`        // Use proxy for LLM API calls (all providers)
	SlackEnabled           bool      `gorm:"default:true" json:"slack_enabled"`                         // Use proxy for Slack
	ZabbixEnabled          bool      `gorm:"default:false" json:"zabbix_enabled"`                       // Use proxy for Zabbix API
	VictoriaMetricsEnabled bool      `gorm:"default:false" json:"victoria_metrics_enabled"`             // Use proxy for VictoriaMetrics API
	CatchpointEnabled      bool      `gorm:"default:false" json:"catchpoint_enabled"`                   // Use proxy for Catchpoint API
	GrafanaEnabled         bool      `gorm:"default:false" json:"grafana_enabled"`                      // Use proxy for Grafana API
	PagerDutyEnabled       bool      `gorm:"default:false" json:"pagerduty_enabled"`                    // Use proxy for PagerDuty API
	NetBoxEnabled          bool      `gorm:"default:false" json:"netbox_enabled"`                       // Use proxy for NetBox API
	K8sEnabled             bool      `gorm:"column:k8s_enabled;default:false" json:"k8s_enabled"`       // Use proxy for Kubernetes API
	JiraEnabled            bool      `gorm:"default:false" json:"jira_enabled"`                         // Use proxy for Jira API
	GitHubEnabled          bool      `gorm:"column:github_enabled;default:false" json:"github_enabled"` // Use proxy for GitHub API
	CreatedAt              time.Time `json:"created_at"`
	UpdatedAt              time.Time `json:"updated_at"`
}

// TableName overrides the table name
func (ProxySettings) TableName() string {
	return "proxy_settings"
}

// IsConfigured returns true if a proxy URL is set
func (p *ProxySettings) IsConfigured() bool {
	return p.ProxyURL != ""
}

// GeneralSettings stores general instance configuration (singleton)
type GeneralSettings struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	BaseURL   string    `gorm:"type:text" json:"base_url"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	// Alert correlation gate settings. Nil means ENABLED (see
	// GetAlertCorrelationEnabled).
	AlertCorrelationEnabled   *bool `gorm:"default:null" json:"alert_correlation_enabled"`
	AlertMonitorWindowMinutes *int  `gorm:"default:null" json:"alert_monitor_window_minutes"`
	// AlertCorrelationPrompt overrides the correlator's rules text (the JSON
	// output contract is always appended in code). Nil or blank means the
	// built-in default, so an install that never edited it picks up
	// improvements to the default on upgrade.
	AlertCorrelationPrompt *string `gorm:"type:text;default:null" json:"alert_correlation_prompt"`
	// AlertCorrelationPromptDefault is filled on GET only, so the UI can show
	// and restore the built-in rules. Never stored.
	AlertCorrelationPromptDefault string `gorm:"-" json:"alert_correlation_prompt_default,omitempty"`

	// EventClassificationEnabled gates the one-shot LLM classification of
	// inbound events (alert, change, info, request). Nil means ENABLED (see
	// GetEventClassificationEnabled). Off: webhook items and listener
	// messages are all alerts and mentions/API tasks are all requests, as
	// before events existed.
	EventClassificationEnabled *bool `gorm:"default:null" json:"event_classification_enabled"`
	// EventClassificationPrompt overrides the classification rules text (the
	// class list and JSON contract are always appended in code). Nil or blank
	// means the built-in default.
	EventClassificationPrompt *string `gorm:"type:text;default:null" json:"event_classification_prompt"`
	// EventClassificationPromptDefault is filled on GET only. Never stored.
	EventClassificationPromptDefault string `gorm:"-" json:"event_classification_prompt_default,omitempty"`

	// IncidentMergeEnabled gates the post-investigation merge pass: after an
	// alert-sourced incident completes, an LLM compares its diagnosed root
	// cause against recent investigated incidents and merges on a confident
	// match. Nil/false = disabled (default).
	IncidentMergeEnabled *bool `gorm:"default:null" json:"incident_merge_enabled"`

	// IncidentAutoCloseEnabled gates the stale-close sweep: alert-sourced
	// incidents with no alert or investigation activity for
	// IncidentAutoCloseMinutes are closed automatically.
	//
	// Unlike the correlation and merge gates, nil means ENABLED. Those are
	// opt-in AI features; this one is lifecycle hygiene. Without it an
	// incident whose alerting system never sends a resolve stays open forever
	// (it is held out of monitor mode by its still-firing alert, and the
	// monitor sweep only ever looks at monitor rows), so every install
	// eventually accumulates a pile of permanently open incidents. Defaulting
	// off would mean shipping that pile-up to everyone who never finds the
	// setting.
	IncidentAutoCloseEnabled *bool `gorm:"default:null" json:"incident_auto_close_enabled"`

	// IncidentAutoCloseMinutes is the inactivity window before the stale-close
	// sweep closes an incident. Nil means the 3-day default.
	IncidentAutoCloseMinutes *int `gorm:"default:null" json:"incident_auto_close_minutes"`

	// MemoryGenerationEnabled gates agent-written memory: off, the agent
	// prompts drop the memory.write instructions and the gateway refuses
	// memory.write and memory.delete. Operator writes (UI, API,
	// Slack feedback) are not affected. Nil means ENABLED, the behavior
	// before this setting existed.
	MemoryGenerationEnabled *bool `gorm:"default:null" json:"memory_generation_enabled"`

	// ProposalAutoApproveKinds are the proposal kinds that are applied without
	// an operator after a successful improvement-evaluator run. Nil or empty
	// means none (the default). Only AutoApprovableProposalKinds count; any
	// other value in the row is ignored.
	ProposalAutoApproveKinds StringList `gorm:"type:jsonb;default:null" json:"proposal_auto_approve_kinds"`
}

// DefaultIncidentAutoCloseMinutes is the inactivity window applied when
// IncidentAutoCloseMinutes is unset: 3 days. Long enough that a slow
// weekday investigation is never closed under an operator, short enough that
// abandoned incidents do not accumulate.
const DefaultIncidentAutoCloseMinutes = 3 * 24 * 60

// GetIncidentAutoCloseEnabled returns the effective stale-close gate,
// defaulting to true when unset. See the field comment for why this default
// differs from the other gates.
func (s *GeneralSettings) GetIncidentAutoCloseEnabled() bool {
	return s.IncidentAutoCloseEnabled == nil || *s.IncidentAutoCloseEnabled
}

// GetIncidentAutoCloseWindow returns the configured stale-close inactivity
// window, defaulting to DefaultIncidentAutoCloseMinutes when unset.
func (s *GeneralSettings) GetIncidentAutoCloseWindow() time.Duration {
	if s.IncidentAutoCloseMinutes == nil {
		return DefaultIncidentAutoCloseMinutes * time.Minute
	}
	return time.Duration(*s.IncidentAutoCloseMinutes) * time.Minute
}

// GetAlertCorrelationEnabled returns the effective correlation gate,
// defaulting to true when unset. Without it every re-fire of a page starts a
// full investigation, and the fingerprint fast path behind the gate is pure
// deduplication that needs no LLM. An explicit false still turns it off.
func (s *GeneralSettings) GetAlertCorrelationEnabled() bool {
	return s.AlertCorrelationEnabled == nil || *s.AlertCorrelationEnabled
}

// GetEventClassificationEnabled returns the effective event classification
// gate, defaulting to true when unset.
func (s *GeneralSettings) GetEventClassificationEnabled() bool {
	return s.EventClassificationEnabled == nil || *s.EventClassificationEnabled
}

// GetMemoryGenerationEnabled returns the effective agent-memory gate,
// defaulting to true when unset.
func (s *GeneralSettings) GetMemoryGenerationEnabled() bool {
	return s.MemoryGenerationEnabled == nil || *s.MemoryGenerationEnabled
}

// GetProposalAutoApproveKinds returns the kinds the operator opted in to,
// limited to AutoApprovableProposalKinds.
func (s *GeneralSettings) GetProposalAutoApproveKinds() []string {
	var kinds []string
	for _, k := range AutoApprovableProposalKinds() {
		if slices.Contains(s.ProposalAutoApproveKinds, k) {
			kinds = append(kinds, k)
		}
	}
	return kinds
}

// GetIncidentMergeEnabled returns the effective merge-gate flag, defaulting
// to false when unset.
func (s *GeneralSettings) GetIncidentMergeEnabled() bool {
	return s.IncidentMergeEnabled != nil && *s.IncidentMergeEnabled
}

// GetAlertMonitorWindow returns the configured monitor window duration,
// defaulting to 60 minutes when nil.
func (s *GeneralSettings) GetAlertMonitorWindow() time.Duration {
	if s.AlertMonitorWindowMinutes == nil {
		return 60 * time.Minute
	}
	return time.Duration(*s.AlertMonitorWindowMinutes) * time.Minute
}

func (GeneralSettings) TableName() string {
	return "general_settings"
}

// APIKeySettings stores API authentication configuration
type APIKeySettings struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	Enabled   bool      `gorm:"default:false" json:"enabled"`
	Keys      JSONB     `gorm:"type:jsonb" json:"keys"` // Array of {key, name, enabled, created_at}
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// APIKeyEntry represents a single API key entry
type APIKeyEntry struct {
	Key       string    `json:"key"`
	Name      string    `json:"name"`
	Enabled   bool      `json:"enabled"`
	CreatedAt time.Time `json:"created_at"`
}

// GetActiveKeys returns all enabled API keys
func (a *APIKeySettings) GetActiveKeys() []string {
	if a.Keys == nil {
		return []string{}
	}

	keysData, ok := a.Keys["keys"].([]interface{})
	if !ok {
		return []string{}
	}

	var activeKeys []string
	for _, k := range keysData {
		keyMap, ok := k.(map[string]interface{})
		if !ok {
			continue
		}
		enabled, _ := keyMap["enabled"].(bool)
		key, _ := keyMap["key"].(string)
		if enabled && key != "" {
			activeKeys = append(activeKeys, key)
		}
	}
	return activeKeys
}

// IsActive returns true if API key authentication is enabled
func (a *APIKeySettings) IsActive() bool {
	return a.Enabled && len(a.GetActiveKeys()) > 0
}

func (APIKeySettings) TableName() string {
	return "api_key_settings"
}

// RetentionSettings stores incident data retention policy configuration (singleton).
// SingletonKey with a unique index ensures only one row can exist at the DB level,
// preventing duplicate rows from concurrent FirstOrCreate calls.
type RetentionSettings struct {
	ID                   uint      `gorm:"primaryKey" json:"id"`
	SingletonKey         string    `gorm:"uniqueIndex;default:'default';not null" json:"-"`
	Enabled              bool      `gorm:"default:true" json:"enabled"`
	RetentionDays        int       `gorm:"default:90" json:"retention_days"`
	CleanupIntervalHours int       `gorm:"default:6" json:"cleanup_interval_hours"`
	CreatedAt            time.Time `json:"created_at"`
	UpdatedAt            time.Time `json:"updated_at"`
}

func (RetentionSettings) TableName() string {
	return "retention_settings"
}

// DefaultRetentionSettings returns the default retention settings values.
func DefaultRetentionSettings() *RetentionSettings {
	return &RetentionSettings{
		SingletonKey:         "default",
		Enabled:              true,
		RetentionDays:        90,
		CleanupIntervalHours: 6,
	}
}

// DefaultFormattingPrompt is the system prompt used by the response formatter
// when no operator-supplied prompt is configured. It provides tone and content
// guidance only; the JSON schema instruction is injected automatically from the
// operator's output shape example and must not be repeated here.
const DefaultFormattingPrompt = `You are a senior incident-response writer. Reformat the agent's investigation into a structured incident summary aimed at on-call engineers.

Base the output on the agent's final response. If a reasoning trace is provided, use it as supporting context only. Do not invent facts that are not supported by the provided input.

Keep the tone factual and concise. Preserve specific identifiers (hosts, services, timestamps, error codes) the agent mentioned. The required output shape is enforced separately.`

// legacyDefaultFormattingPrompt is the exact system prompt that was seeded by
// DefaultFormattingSettings() before the operator-controlled output schema
// feature landed. Existing installs may have this value stored verbatim.
const legacyDefaultFormattingPrompt = `You are a senior incident-response writer. Reformat the agent's investigation into a structured incident summary aimed at on-call engineers.

Use the full reasoning trace as context but base the output on the agent's final response. Do not invent facts that are not supported by the trace.

Field guidance:
- Status ("status"): one of "resolved", "unresolved", or "escalate" — choose the word that best matches the outcome. Use exactly one of the three values with no additional text.
- Summary ("summary"): 1-3 sentences describing what happened and the suspected root cause. Be factual and concise; preserve specific identifiers (hosts, services, timestamps, error codes).
- Actions taken ("actions_taken"): each entry is one concrete step the agent performed. Use past tense. Omit steps with no observable effect. Empty array is valid.
- Recommendations ("recommendations"): each entry is one actionable next step for a human. Omit if none apply. Empty array is valid.

Keep the tone factual and concise. The JSON output schema is enforced automatically — focus on accurate, useful content.`

// IsLegacyDefaultFormattingPrompt reports whether s is the exact pre-schema-feature
// default prompt. The formatter substitutes DefaultFormattingPrompt when it detects
// this so upgraded installs with a custom OutputSchemaExample do not receive
// stale field-specific guidance that conflicts with the injected schema instruction.
func IsLegacyDefaultFormattingPrompt(s string) bool {
	return strings.TrimSpace(s) == strings.TrimSpace(legacyDefaultFormattingPrompt)
}

// FormattingSettings stores the global response-formatter prompt that runs as
// a one-shot LLM call after each incident finishes investigating. The
// formatted text replaces incident.response, while incident.full_log keeps the
// raw reasoning. SingletonKey with a unique index ensures only one row exists.
type FormattingSettings struct {
	ID                  uint      `gorm:"primaryKey" json:"id"`
	SingletonKey        string    `gorm:"uniqueIndex;default:'default';not null" json:"-"`
	Enabled             bool      `gorm:"default:false" json:"enabled"`
	SystemPrompt        string    `gorm:"type:text" json:"system_prompt"`
	MaxTokens           int       `gorm:"default:1500" json:"max_tokens"`
	Temperature         float64   `gorm:"default:0.2" json:"temperature"`
	OutputSchemaExample string    `gorm:"type:text" json:"output_schema_example"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

func (FormattingSettings) TableName() string {
	return "formatting_settings"
}

// DefaultFormattingSettings returns the default formatting settings values.
// Disabled by default so existing behaviour (raw agent response) is preserved
// until an operator opts in via the UI.
func DefaultFormattingSettings() *FormattingSettings {
	return &FormattingSettings{
		SingletonKey: "default",
		Enabled:      false,
		SystemPrompt: DefaultFormattingPrompt,
		MaxTokens:    1500,
		Temperature:  0.2,
	}
}
