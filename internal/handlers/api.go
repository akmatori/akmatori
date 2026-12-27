package handlers

import (
	"net/http"
	"strings"
	"sync"

	"github.com/akmatori/akmatori/internal/alerts/extraction"
	"github.com/akmatori/akmatori/internal/executor"
	"github.com/akmatori/akmatori/internal/services"
	slackutil "github.com/akmatori/akmatori/internal/slack"
)

// APIHandler handles API endpoints for the UI and skill communication
type APIHandler struct {
	skillService         services.SkillIncidentManager
	toolService          services.ToolManager
	contextService       services.ContextManager
	alertService         services.AlertManager
	agentExecutor        *executor.Executor
	agentWSHandler       *AgentWSHandler
	slackManager         *slackutil.Manager
	runbookService       services.RunbookManager
	memoryService        services.MemoryManager
	memoryDrafter        *services.MemoryDrafter // nil-safe: Draft falls back without an LLM
	contextSummaries     services.ContextSummaryManager
	httpConnectorService services.HTTPConnectorManager
	mcpServerService     services.MCPServerManager
	connectorService     services.ConnectorManager
	mcpGateway           services.MCPGateway
	mcpOAuth             *services.MCPOAuthService
	channelService       services.ChannelManager
	providerRegistry     services.ProviderRegistry
	cronService          services.CronJobManager
	proposalService      services.ProposalManager
	staleIncidentCloser  services.StaleIncidentCloser
	memoryExtractor      services.MemoryExtractionManager // nil = the rerun endpoint answers 503
	responseFormatter    *services.ResponseFormatter
	eventService         *services.EventService
	alertExtractor       *extraction.AlertExtractor
	reportedAlerts       reportedAlertProcessor
	alertChannelReloader func()       // called after alert source create/update/delete to reload Slack channel mappings
	gatewayReloader      func() error // called after HTTP connector CRUD to reload gateway tools
	mcpServerReloader    func() error // called after MCP server CRUD to reload gateway MCP proxy tools
	generalSettingsMu    sync.Mutex   // serializes the read-change-save of PUT /api/settings/general
}

// NewAPIHandler creates a new API handler
func NewAPIHandler(skillService services.SkillIncidentManager, toolService services.ToolManager, contextService services.ContextManager, alertService services.AlertManager, agentExecutor *executor.Executor, agentWSHandler *AgentWSHandler, slackManager *slackutil.Manager, runbookService services.RunbookManager, memoryService services.MemoryManager, httpConnectorService services.HTTPConnectorManager, mcpServerService services.MCPServerManager) *APIHandler {
	return &APIHandler{
		skillService:         skillService,
		toolService:          toolService,
		contextService:       contextService,
		alertService:         alertService,
		agentExecutor:        agentExecutor,
		agentWSHandler:       agentWSHandler,
		slackManager:         slackManager,
		runbookService:       runbookService,
		memoryService:        memoryService,
		httpConnectorService: httpConnectorService,
		mcpServerService:     mcpServerService,
	}
}

// SetAlertChannelReloader sets the callback invoked after alert source create/update/delete
// to reload Slack channel mappings at runtime.
func (h *APIHandler) SetAlertChannelReloader(fn func()) {
	h.alertChannelReloader = fn
}

// SetResponseFormatter wires the ResponseFormatter used to apply the
// configured global formatting prompt to the agent's final response before
// it is persisted. Optional — when unset (or formatting is disabled),
// the raw agent response flows through unchanged.
func (h *APIHandler) SetResponseFormatter(f *services.ResponseFormatter) {
	h.responseFormatter = f
}

// SetGatewayReloader sets the callback invoked after HTTP connector create/update/delete
// to reload MCP Gateway tool registrations.
func (h *APIHandler) SetGatewayReloader(fn func() error) {
	h.gatewayReloader = fn
}

// SetMCPServerReloader sets the callback invoked after MCP server create/update/delete
// to reload MCP Gateway proxy tool registrations.
func (h *APIHandler) SetMCPServerReloader(fn func() error) {
	h.mcpServerReloader = fn
}

// SetConnectorService wires /api/connectors and the connector linking of
// newly created tools, alert sources, integrations and MCP servers.
// Optional: without it the per-part endpoints work as before.
func (h *APIHandler) SetConnectorService(svc services.ConnectorManager) {
	h.connectorService = svc
}

// SetMCPGateway wires the gateway client used for MCP connection tests and
// status. Optional; the test and status endpoints return 503 without it.
func (h *APIHandler) SetMCPGateway(gw services.MCPGateway) {
	h.mcpGateway = gw
}

// SetMCPOAuthService wires the OAuth flow for remote MCP servers.
func (h *APIHandler) SetMCPOAuthService(svc *services.MCPOAuthService) {
	h.mcpOAuth = svc
}

// SetChannelManager wires the ChannelManager used by /api/integrations and
// /api/channels. Optional; routes return 503 when unset so the API still
// boots without the new infrastructure (graceful degradation per CLAUDE.md).
func (h *APIHandler) SetChannelManager(svc services.ChannelManager) {
	h.channelService = svc
}

// SetProviderRegistry wires the messaging provider registry used to validate
// integration provider names at create time. Optional; when unset the handler
// falls back to the database.IsValidMessagingProvider whitelist so the model
// constants remain the source of truth.
func (h *APIHandler) SetProviderRegistry(reg services.ProviderRegistry) {
	h.providerRegistry = reg
}

// SetCronJobManager wires the CronJobManager that backs /api/cron-jobs.
// Optional — when unset the cron endpoints return 503 so the rest of the API
// boots without the scheduler (per CLAUDE.md graceful-degradation rule).
func (h *APIHandler) SetCronJobManager(svc services.CronJobManager) {
	h.cronService = svc
}

// SetProposalService wires the ProposalManager that backs /api/proposals.
// Optional — when unset the proposal endpoints return 503 so the rest of the
// API boots without the self-improvement loop (graceful degradation).
func (h *APIHandler) SetProposalService(svc services.ProposalManager) {
	h.proposalService = svc
}

// reportedAlertProcessor runs an alert reported by a person through the
// correlation gate. Implemented by AlertHandler.
type reportedAlertProcessor interface {
	ProcessReportedAlert(r ReportedAlert) (incidentUUID string, linked bool, err error)
}

// SetEventIntake wires event recording and classification for
// POST /api/incidents and proposal chat. Optional — when unset, API tasks
// start agent runs with no events row, as before.
func (h *APIHandler) SetEventIntake(eventService *services.EventService, extractor *extraction.AlertExtractor, reported reportedAlertProcessor) {
	h.eventService = eventService
	h.alertExtractor = extractor
	h.reportedAlerts = reported
}

// SetStaleIncidentCloser wires the stale-close sweep behind
// /api/incidents/sweep-stale. Optional — when unset the endpoint returns 503;
// the background ticker in main.go is what actually keeps incidents tidy, so
// the API surface is a convenience, not a requirement.
func (h *APIHandler) SetStaleIncidentCloser(svc services.StaleIncidentCloser) {
	h.staleIncidentCloser = svc
}

// SetMemoryExtractor wires the post-incident memory pass behind
// POST /api/incidents/{uuid}/extract-memory.
func (h *APIHandler) SetMemoryExtractor(e services.MemoryExtractionManager) {
	h.memoryExtractor = e
}

// SetMemoryDrafter wires the drafter behind POST /api/memories/from-text.
// Unset, the endpoint still works with the deterministic draft.
func (h *APIHandler) SetMemoryDrafter(d *services.MemoryDrafter) {
	h.memoryDrafter = d
}

// SetContextSummaries wires the summary memories of context files. Unset,
// uploads get no summary.
func (h *APIHandler) SetContextSummaries(m services.ContextSummaryManager) {
	h.contextSummaries = m
}

// reloadAlertChannels triggers the alert channel reload callback if set
func (h *APIHandler) reloadAlertChannels() {
	if h.alertChannelReloader != nil {
		go h.alertChannelReloader()
	}
}

// SetupRoutes sets up all API routes
func (h *APIHandler) SetupRoutes(mux *http.ServeMux) {
	// Skills management
	mux.HandleFunc("/api/skills", h.handleSkills)
	mux.HandleFunc("/api/skills/", h.handleSkillByName)
	mux.HandleFunc("/api/skills/sync", h.handleSkillsSync)

	// Tool types and instances
	mux.HandleFunc("/api/tool-types", h.handleToolTypes)
	mux.HandleFunc("/api/tools", h.handleTools)
	mux.HandleFunc("/api/tools/", h.handleToolByID)

	// Incidents — exact-method prefix routes resolve before the wildcard catch-all.
	mux.HandleFunc("/api/incidents", h.handleIncidents)
	mux.HandleFunc("GET /api/incidents/{uuid}/alerts", h.handleIncidentAlerts)
	mux.HandleFunc("GET /api/incidents/{uuid}/response", h.handleIncidentResponse)
	mux.HandleFunc("GET /api/incidents/{uuid}", h.handleIncidentByID)
	mux.HandleFunc("POST /api/incidents/{uuid}/close", h.handleIncidentClose)
	mux.HandleFunc("POST /api/incidents/{uuid}/extract-memory", h.handleIncidentExtractMemory)
	mux.HandleFunc("POST /api/incidents/extract-memory-backfill", h.handleIncidentExtractMemoryBackfill)
	mux.HandleFunc("POST /api/incidents/sweep-stale", h.handleIncidentSweepStale)
	// Request work: agent runs that are not incidents (Slack and API
	// requests, cron ticks, proposal chats), keyed by their scope.
	mux.HandleFunc("GET /api/requests/{uuid}", h.handleRequestByID)
	mux.HandleFunc("GET /api/requests/{uuid}/response", h.handleRequestResponse)

	// Alert management: unlink spawns a fresh investigation; move reassigns the
	// alert to a chosen incident (empty target == unlink); resolve manually
	// marks a firing alert resolved.
	mux.HandleFunc("POST /api/alerts/{uuid}/unlink", h.handleAlertUnlink)
	mux.HandleFunc("POST /api/alerts/{uuid}/move", h.handleAlertMove)
	mux.HandleFunc("POST /api/alerts/{uuid}/resolve", h.handleAlertResolve)

	// Events feed: every inbound item from the events table.
	mux.HandleFunc("GET /api/events", h.handleEvents)
	mux.HandleFunc("GET /api/events/raw", h.handleEventRaw)

	// Slack settings (removed; returns 410 Gone — use /api/integrations and
	// /api/channels). Route kept so clients on the old endpoint see a clear
	// error instead of a generic 404.
	mux.HandleFunc("/api/settings/slack", h.handleSlackSettings)

	// Messaging integrations (provider configurations) and Channels
	mux.HandleFunc("/api/integrations", h.handleIntegrations)
	mux.HandleFunc("/api/integrations/", h.handleIntegrationByUUID)
	mux.HandleFunc("/api/channels", h.handleChannels)
	mux.HandleFunc("/api/channels/", h.handleChannelByUUID)

	// Cron jobs (scheduled LLM or agent runs that post to a Channel)
	mux.HandleFunc("/api/cron-jobs", h.handleCronJobs)
	mux.HandleFunc("/api/cron-jobs/", h.handleCronJobByUUID)

	// LLM settings
	mux.HandleFunc("/api/settings/llm", h.handleLLMSettings)
	mux.HandleFunc("/api/settings/llm/codex-auth", h.handleCodexAuth)
	mux.HandleFunc("/api/settings/llm/test", h.handleLLMTest)
	mux.HandleFunc("/api/settings/llm/", h.handleLLMSettingsByID)

	// Runtime status for the UI status bar (worker connection)
	mux.HandleFunc("GET /api/system/status", h.handleSystemStatus)

	// General settings
	mux.HandleFunc("/api/settings/general", h.handleGeneralSettings)

	// Proxy settings
	mux.HandleFunc("/api/settings/proxy", h.handleProxySettings)

	// Retention settings
	mux.HandleFunc("/api/settings/retention", h.handleRetentionSettings)

	// Formatting settings (removed; returns 410 Gone — use /api/formatting-rules)
	mux.HandleFunc("/api/settings/formatting", h.handleFormattingSettings)

	// Per-flow formatting rules
	mux.HandleFunc("/api/formatting-rules", h.handleFormattingRules)
	mux.HandleFunc("PUT /api/formatting-rules/reorder", h.handleFormattingRulesReorder)
	mux.HandleFunc("PUT /api/formatting-rules/{uuid}", h.handleFormattingRuleByUUID)
	mux.HandleFunc("DELETE /api/formatting-rules/{uuid}", h.handleFormattingRuleByUUID)

	// Connectors: the grouping of tools, alert sources, messaging
	// integrations and MCP servers shown on the Connectors page
	mux.HandleFunc("/api/connectors", h.handleConnectors)
	mux.HandleFunc("/api/connectors/", h.handleConnectorByUUID)

	// Context files
	mux.HandleFunc("/api/context", h.handleContext)
	mux.HandleFunc("/api/context/", h.handleContextByID)
	mux.HandleFunc("/api/context/validate", h.handleContextValidate)

	// Runbooks
	mux.HandleFunc("/api/runbooks", h.handleRunbooks)
	mux.HandleFunc("/api/runbooks/", h.handleRunbookByID)

	// Cross-incident memory
	mux.HandleFunc("/api/memories", h.handleMemories)
	mux.HandleFunc("/api/memories/scopes", h.handleMemoryScopes)
	mux.HandleFunc("/api/memories/", h.handleMemoryByID)
	mux.HandleFunc("POST /api/incidents/{uuid}/feedback", h.handleIncidentFeedback)

	// Self-improvement proposals (generated by the improvement-evaluator cron,
	// reviewed/refined/approved by operators)
	mux.HandleFunc("/api/proposals", h.handleProposals)
	mux.HandleFunc("GET /api/proposals/count", h.handleProposalsCount)
	mux.HandleFunc("GET /api/proposals/{uuid}", h.handleProposalByUUID)
	mux.HandleFunc("POST /api/proposals/{uuid}/approve", h.handleProposalApprove)
	mux.HandleFunc("POST /api/proposals/{uuid}/reject", h.handleProposalReject)
	mux.HandleFunc("GET /api/proposals/{uuid}/chat", h.handleProposalChatGet)
	mux.HandleFunc("POST /api/proposals/{uuid}/chat", h.handleProposalChatPost)

	// HTTP connectors
	mux.HandleFunc("/api/http-connectors", h.handleHTTPConnectors)
	mux.HandleFunc("/api/http-connectors/", h.handleHTTPConnectorByID)

	// MCP servers (admin-only)
	mux.HandleFunc("/api/mcp-servers", h.handleMCPServers)
	mux.HandleFunc("/api/mcp-servers/", h.handleMCPServerByID)

	// Alert source types and instances
	mux.HandleFunc("/api/alert-source-types", h.handleAlertSourceTypes)
	mux.HandleFunc("/api/alert-sources", h.handleAlertSources)
	mux.HandleFunc("/api/alert-sources/", h.handleAlertSourceByUUID)

	// API documentation (public, no auth required)
	mux.HandleFunc("GET /api/docs", h.handleDocs)
	mux.HandleFunc("GET /api/openapi.yaml", h.handleOpenAPISpec)
}

// ========== Utility Functions ==========

// splitPath splits a URL path by slashes
func splitPath(path string) []string {
	result := []string{}
	current := ""
	for _, char := range path {
		if char == '/' {
			if current != "" {
				result = append(result, current)
				current = ""
			}
		} else {
			current += string(char)
		}
	}
	if current != "" {
		result = append(result, current)
	}
	return result
}

// containsString checks if a string contains a substring (helper for error matching)
func containsString(s, substr string) bool {
	return strings.Contains(s, substr)
}
