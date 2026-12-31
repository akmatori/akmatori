package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/akmatori/akmatori/internal/alerts/adapters"
	"github.com/akmatori/akmatori/internal/alerts/extraction"
	"github.com/akmatori/akmatori/internal/config"
	"github.com/akmatori/akmatori/internal/database"
	"github.com/akmatori/akmatori/internal/executor"
	"github.com/akmatori/akmatori/internal/handlers"
	"github.com/akmatori/akmatori/internal/logging"
	"github.com/akmatori/akmatori/internal/messaging"
	"github.com/akmatori/akmatori/internal/middleware"
	"github.com/akmatori/akmatori/internal/services"
	"github.com/akmatori/akmatori/internal/setup"
	slackutil "github.com/akmatori/akmatori/internal/slack"
	"github.com/joho/godotenv"
	"github.com/slack-go/slack"
	"github.com/slack-go/slack/socketmode"
	"gorm.io/gorm/logger"
)

func main() {
	logging.Init()

	// Load .env file if it exists (ignore error if file doesn't exist)
	if err := godotenv.Load(); err != nil {
		slog.Info("no .env file found or error loading it (this is fine if using environment variables)", "err", err)
	}

	// Load configuration
	cfg, err := config.Load()
	if err != nil {
		slog.Error("failed to load configuration", "err", err)
		os.Exit(1)
	}

	slog.Info("starting Akmatori")

	// Step 1: Initialize database connection FIRST (needed for secret resolution)
	if err := database.Connect(cfg.DatabaseURL, logger.Warn); err != nil {
		slog.Error("failed to connect to database", "err", err)
		os.Exit(1)
	}
	slog.Info("database connection established")

	// Step 2: Run database migrations (creates system_settings table)
	if err := database.AutoMigrate(); err != nil {
		slog.Error("failed to run database migrations", "err", err)
		os.Exit(1)
	}

	// Step 3: Initialize default database records
	if err := database.InitializeDefaults(); err != nil {
		slog.Error("failed to initialize database defaults", "err", err)
		os.Exit(1)
	}

	// Runs still marked running were in flight when the previous process
	// stopped. Their callbacks died with it, so nothing else can finalize them.
	if n, err := database.FailInterruptedAgentRuns("interrupted: the API restarted before the run finished"); err != nil {
		slog.Warn("failed to finalize interrupted agent runs", "err", err)
	} else if n > 0 {
		slog.Info("finalized interrupted agent runs", "count", n)
	}

	// Step 4: Resolve secrets from env > DB > auto-generate
	jwtSecret := setup.ResolveJWTSecret(cfg.JWTSecret)
	passwordHash, setupRequired, err := setup.ResolveAdminPassword(cfg.AdminPassword)
	if err != nil {
		slog.Error("failed to resolve admin password", "err", err)
		os.Exit(1)
	}

	if setupRequired {
		slog.Warn("*** SETUP MODE *** — Visit the web UI to set your admin password")
	}

	// Step 5: Create JWT middleware with resolved secrets
	jwtAuthMiddleware := middleware.NewJWTAuthMiddleware(&middleware.JWTAuthConfig{
		Enabled:           true,
		SetupMode:         setupRequired,
		AdminUsername:     cfg.AdminUsername,
		AdminPasswordHash: passwordHash,
		JWTSecret:         jwtSecret,
		JWTExpiryHours:    cfg.JWTExpiryHours,
		SkipPaths: []string{
			"/health",
			"/webhook/*",
			"/auth/login",
			"/auth/setup",
			"/auth/setup-status",
			"/ws/agent",         // WebSocket endpoint for Agent worker (internal)
			"/api/docs",         // Swagger UI (public)
			"/api/openapi.yaml", // OpenAPI spec (public)
			// OAuth redirect back from a remote MCP server's authorization
			// server; protected by the one-time state of a flow an operator
			// started while logged in.
			services.OAuthCallbackPath,
		},
	})
	slog.Info("JWT authentication enabled", "user", cfg.AdminUsername)

	// Initialize tool service
	toolService := services.NewToolService()
	slog.Info("tool service initialized")

	// MCP servers that used a namespace a built-in tool took over (github,
	// gitea) move to <ns>_mcp first: the seed below looks tool types up by
	// name, and a managed MCP tool type has its server's prefix as name.
	services.RenameReservedMCPNamespaces(database.GetDB())

	// Ensure tool types exist in database
	if err := toolService.EnsureToolTypes(); err != nil {
		slog.Warn("failed to ensure tool types", "err", err)
	} else {
		slog.Info("tool types ready")
	}

	// Seed the improvement-evaluator system cron (built-ins incidents +
	// proposals; type-only, so no tool instance is needed).
	if err := database.SeedImprovementEvaluatorCron(); err != nil {
		slog.Warn("failed to seed improvement-evaluator cron", "err", err)
	}

	// Data directory for skills and incidents (hardcoded)
	const dataDir = "/akmatori"

	// Initialize context service
	contextService, err := services.NewContextService(dataDir)
	if err != nil {
		slog.Error("failed to initialize context service", "err", err)
		os.Exit(1)
	}
	slog.Info("context service initialized", "context_dir", contextService.GetContextDir())

	// Initialize Agent WebSocket handler for orchestrator communication.
	// Created before SkillService so it can be wired in as the OneShotLLMCaller
	// (used by TitleGenerator and any other provider-agnostic LLM call sites).
	agentWSHandler := handlers.NewAgentWSHandler()
	slog.Info("agent WebSocket handler initialized")

	// Initialize skill service
	skillService := services.NewSkillService(dataDir, toolService, contextService, agentWSHandler)
	slog.Info("skill service initialized", "data_dir", dataDir)

	// Initialize Memory service BEFORE regenerating SKILL.md files.
	// generateSkillMd embeds the per-scope MEMORY.md manifest into each
	// SKILL.md it writes; if the on-disk manifests are stale (e.g. memories
	// were inserted directly into Postgres while the API was down), the
	// regenerated SKILL.md files would bake in the stale view and stay
	// stale until the next restart or manual skill edit.
	memoryService := services.NewMemoryService(dataDir)
	// One time, before the disk becomes a pure read-only mirror: import memory
	// files an operator or the old memory-writer subagent left on disk, so
	// hand edits are not overwritten by the first sync.
	if services.IngestDiskMemoriesOnce(memoryService) {
		if err := memoryService.SyncMemoryFiles(); err != nil {
			slog.Warn("failed to sync memory files", "err", err)
		}
	}

	// Seed the generated connected-tools system skill (every connected tool,
	// rendered once; replaces the per-skill tool mapping).
	if err := skillService.EnsureConnectedToolsSkill(); err != nil {
		slog.Warn("failed to seed connected-tools skill", "err", err)
	}

	// Regenerate all SKILL.md files (now seeing the freshly synced memory manifests).
	if err := skillService.RegenerateAllSkillMds(); err != nil {
		slog.Warn("failed to regenerate SKILL.md files", "err", err)
	}
	services.WarnRetiredKnowledgeReferences(database.GetDB(), skillService.GetSkillDir(""))
	services.WarnConnectorWritesOff(database.GetDB())

	// Initialize agent executor
	agentExecutor := executor.NewExecutor()
	slog.Info("agent executor initialized")

	// Initialize Alert service
	alertService := services.NewAlertService()
	slog.Info("alert service initialized")

	// Initialize Runbook service. Runbooks aren't embedded in SKILL.md,
	// so their sync order doesn't affect skill regeneration above.
	runbookService := services.NewRunbookService(dataDir)
	slog.Info("runbook service initialized")

	// Sync runbook files on startup
	if err := runbookService.SyncRunbookFiles(); err != nil {
		slog.Warn("failed to sync runbook files", "err", err)
	}

	// After a run that changed memories (gateway memory.write / delete),
	// regenerate SKILL.md files and refresh the read-only disk mirror.
	skillService.SetMemoryRefresher(memoryService)
	skillService.SetMemoryCiter(memoryService)

	// Initialize default alert source types
	if err := alertService.InitializeDefaultSourceTypes(); err != nil {
		slog.Warn("failed to initialize alert source types", "err", err)
	}

	// Initialize Slack manager with hot-reload support
	slackManager := slackutil.NewManager()

	// Get initial Slack settings from database
	slackSettings, err := database.GetSlackSettings()
	if err != nil {
		slog.Warn("could not load Slack settings", "err", err)
		slackSettings = &database.SlackSettings{Enabled: false}
	}

	// Initialize Slack handler (will be used when Slack is enabled).
	// Stored in an atomic.Pointer because it is written from the slackManager
	// event-handler goroutine (on socket-mode connect or credential reload) and
	// read from HTTP request goroutines via the SetAlertChannelReloader
	// closure. Without the atomic, the read+write pair is a data race that the
	// race detector flags and that could surface as a torn pointer in production.
	var slackHandler atomic.Pointer[handlers.SlackHandler]

	// Initialize Alert handler (needed before Slack handler setup)
	// Initialize channel resolver (will be set when Slack connects)
	var channelResolver *slackutil.ChannelResolver

	alertHandler := handlers.NewAlertHandler(
		cfg,
		slackManager,
		agentExecutor,
		agentWSHandler,
		skillService,
		alertService,
		channelResolver,
	)

	// Slack summarizer compresses final agent output to fit Slack's byte cap
	// using the same provider-agnostic worker oneshot path as TitleGenerator.
	slackSummarizer := services.NewSlackSummarizer(agentWSHandler)
	alertHandler.SetSlackSummarizer(slackSummarizer)

	// Response formatter applies the configured global formatting prompt to
	// the agent's final response before it is persisted and posted to Slack.
	// Disabled by default — when off, calls passthrough to the raw response.
	responseFormatter := services.NewResponseFormatter(agentWSHandler)
	alertHandler.SetResponseFormatter(responseFormatter)

	// Channel service + messaging provider registry wire outbound posting to
	// the Integration/Channel rows. The slack provider is registered with the
	// live manager so it reads the current client at call time (manager swaps
	// clients on credential reload).
	channelService := services.NewChannelService()
	providerRegistry := messaging.NewRegistry()
	providerRegistry.Register(messaging.NewSlackProvider(slackManager))
	// Telegram and Discord are outbound-only Bot API providers; they read
	// the bot token from the channel's Integration at call time, so
	// credential edits take effect without a reload.
	providerRegistry.Register(messaging.NewTelegramProvider())
	providerRegistry.Register(messaging.NewDiscordProvider())
	providerRegistry.Register(messaging.NewZulipProvider())
	alertHandler.SetChannelService(channelService)
	alertHandler.SetProviderRegistry(providerRegistry)

	// Alert correlator reads its config live from GeneralSettings on each call,
	// so no startup config block is needed. Changes take effect immediately without a restart.
	alertCorrelator := services.NewAlertCorrelator(agentWSHandler, database.GetDB())
	alertHandler.SetAlertCorrelator(alertCorrelator)
	slog.Info("alert correlator ready (live config)")

	// Event store: every inbound item (webhook items, Slack messages and
	// mentions, API tasks, cron ticks, proposal chat) is stored and classified
	// as alert, change, info or request. Only alerts reach the correlation
	// gate above.
	eventService := services.NewEventService(database.GetDB(), agentWSHandler)
	alertHandler.SetEventService(eventService)

	// Post-investigation merger: after an alert incident completes, compares
	// its diagnosed root cause against recent investigated incidents and
	// merges on a confident match. Flag-gated (IncidentMergeEnabled), config
	// read live per call.
	incidentMerger := services.NewIncidentMerger(agentWSHandler, database.GetDB(), providerRegistry)
	skillService.SetIncidentMerger(incidentMerger)
	slog.Info("incident merger ready (live config)")

	// Set up event handler for when Slack connects
	// Note: We receive the client directly to avoid deadlock (can't call GetClient while holding lock)
	slackManager.SetEventHandler(func(socketClient *socketmode.Client, client *slack.Client) {
		// Create handler with current client
		handler := handlers.NewSlackHandler(
			client,
			agentExecutor,
			agentWSHandler,
			skillService,
			agentWSHandler,
		)

		// Wire up alert channel support
		handler.SetAlertHandler(alertHandler)
		handler.SetEventService(eventService)
		handler.SetAlertService(alertService)
		// ChannelService is the source of truth for listener channels after
		// Task 6 of the unified-channels plan; LoadListenerChannels reads
		// from the channels table.
		handler.SetChannelService(channelService)
		handler.SetSlackSummarizer(slackSummarizer)
		handler.SetResponseFormatter(responseFormatter)
		// Wire LLM-classified Slack feedback capture: thread replies on incident
		// threads run through the classifier and persist as global feedback memory.
		handler.SetMemoryManager(memoryService)
		handler.SetFeedbackClassifier(services.NewFeedbackClassifier(agentWSHandler))

		// Try to get bot user ID and team ID for self-message filtering and Streaming API
		if authTest, err := client.AuthTest(); err == nil {
			handler.SetBotUserID(authTest.UserID)
			handler.SetTeamID(authTest.TeamID)
			alertHandler.SetTeamID(authTest.TeamID)
			slog.Info("Slack bot user ID", "user_id", authTest.UserID, "team_id", authTest.TeamID)
		} else {
			slog.Warn("could not get bot user ID", "err", err)
		}

		// Load listener channel configurations from the channels table.
		if err := handler.LoadListenerChannels(); err != nil {
			slog.Warn("failed to load listener channels", "err", err)
		}

		// Publish the fully-initialised handler atomically so the API
		// reloader closure observes a complete value (no torn pointer or
		// partially-wired handler).
		slackHandler.Store(handler)

		handler.HandleSocketMode(socketClient)
		slog.Info("Slack components initialized (with listener channel support)")
	})

	slackEnabled := slackSettings.IsActive()
	if slackEnabled {
		slog.Info("Slack integration is ENABLED")
	} else {
		slog.Info("Slack integration is DISABLED (configure in Settings)")
	}

	// Register all alert adapters
	alertHandler.RegisterAdapter(adapters.NewAlertmanagerAdapter())
	alertHandler.RegisterAdapter(adapters.NewZabbixAdapter())
	alertHandler.RegisterAdapter(adapters.NewPagerDutyAdapter())
	alertHandler.RegisterAdapter(adapters.NewGrafanaAdapter())
	alertHandler.RegisterAdapter(adapters.NewDatadogAdapter())
	slog.Info("alert adapters registered: alertmanager, zabbix, pagerduty, grafana, datadog")

	// Initialize HTTP handler
	httpHandler := handlers.NewHTTPHandler(alertHandler)

	// Initialize API handler for skill communication and management
	httpConnectorService := services.NewHTTPConnectorService()
	mcpServerService := services.NewMCPServerService()
	apiHandler := handlers.NewAPIHandler(skillService, toolService, contextService, alertService, agentExecutor, agentWSHandler, slackManager, runbookService, memoryService, httpConnectorService, mcpServerService)
	apiHandler.SetResponseFormatter(responseFormatter)
	apiHandler.SetMemoryDrafter(services.NewMemoryDrafter(agentWSHandler))
	contextSummarizer := services.NewContextFileSummarizer(agentWSHandler, contextService, memoryService)
	if err := contextSummarizer.ResetInterrupted(); err != nil {
		slog.Warn("failed to reset interrupted context file summaries", "err", err)
	}
	apiHandler.SetContextSummaries(contextSummarizer)
	apiHandler.SetEventIntake(eventService, extraction.NewAlertExtractor(agentWSHandler), alertHandler)
	// Wire the Integrations + Channels CRUD surface. /api/settings/slack is
	// retired (returns 410 Gone) — operators configure Slack via
	// /api/integrations and /api/channels.
	apiHandler.SetChannelManager(channelService)
	apiHandler.SetProviderRegistry(providerRegistry)

	// Cron runner: scheduler + CRUD for /api/cron-jobs. Started below after
	// HTTP routes are registered so the runner only begins ticking once the
	// rest of the API surface is in place. agentWSHandler is the IncidentRunner
	// — every cron tick spawns a cron-agent investigation through the same
	// WebSocket as alert/Slack flows.
	cronRunner := services.NewCronRunner(channelService, providerRegistry, skillService, agentWSHandler)
	cronRunner.SetResponseFormatter(responseFormatter)
	cronRunner.SetEventService(eventService)
	apiHandler.SetCronJobManager(cronRunner)

	// Self-improvement proposals: apply-on-approve goes through the same
	// services operators use (runbooks, memories, crons, skill prompts), so
	// disk sync / runner reload / SKILL.md regen all behave like manual edits.
	proposalService := services.NewProposalService(database.GetDB(), runbookService, memoryService, cronRunner, skillService)
	proposalService.SetManifestRefresher(skillService)
	if err := proposalService.ResetInterrupted(); err != nil {
		slog.Warn("failed to reset interrupted proposal applies", "err", err)
	}
	apiHandler.SetProposalService(proposalService)
	// Opt-in: after a successful improvement-evaluator run, apply its
	// proposals of the kinds the operator chose (none by default).
	cronRunner.SetProposalAutoApprover(proposalService)

	// Stale incident close: closes alert-sourced incidents that have seen no
	// alert or investigation activity for the configured window. Constructed
	// here so the on-demand/dry-run endpoint is live from the moment routes are
	// registered; the background ticker starts further down, once ctx exists.
	staleCloseService := services.NewStaleCloseService(database.GetDB())
	apiHandler.SetStaleIncidentCloser(staleCloseService)

	// Post-incident memory pass: alert investigations no longer write memory
	// during the run; when an incident closes, a one-shot call reads the
	// outcome and the transcripts and writes graded memories. Every close
	// path queues the row and kicks the loop (started below, once ctx exists).
	memoryExtractor := services.NewIncidentMemoryExtractor(database.GetDB(), agentWSHandler, memoryService, skillService)
	if err := memoryExtractor.ResetInterrupted(); err != nil {
		slog.Warn("failed to re-queue interrupted memory extractions", "err", err)
	}
	memoryExtractor.SetIncidentsDir(filepath.Join(dataDir, "incidents"))
	apiHandler.SetMemoryExtractor(memoryExtractor)
	skillService.SetExtractionKicker(memoryExtractor)
	staleCloseService.SetExtractionKicker(memoryExtractor)

	// Wire listener channel reload: when channels (or, transitionally, alert
	// sources) are created/updated/deleted via API, reload the Slack handler's
	// channel mappings so changes take effect immediately.
	apiHandler.SetAlertChannelReloader(func() {
		if handler := slackHandler.Load(); handler != nil {
			handler.ReloadListenerChannels()
		}
	})

	// Wire MCP Gateway reload: when HTTP connectors are created/updated/deleted via API,
	// reload the gateway's tool registrations so changes take effect immediately.
	mcpGatewayURL := os.Getenv("MCP_GATEWAY_URL")
	if mcpGatewayURL == "" {
		mcpGatewayURL = "http://mcp-gateway:8080"
	}
	apiHandler.SetGatewayReloader(handlers.GatewayReloadFunc(mcpGatewayURL))
	apiHandler.SetMCPServerReloader(handlers.GatewayMCPReloadFunc(mcpGatewayURL))
	mcpGateway := services.NewMCPGatewayClient(mcpGatewayURL)
	apiHandler.SetMCPGateway(mcpGateway)
	// connected-tools/SKILL.md lists MCP server and HTTP connector functions
	// from the gateway registry; re-render every 5 minutes so functions
	// discovered after a reload reach the file.
	skillService.SetGatewayToolLister(mcpGateway)
	skillService.StartConnectedToolsRefresh(context.Background(), 5*time.Minute)

	// Connectors: group tool instances, alert sources, messaging
	// integrations and MCP servers for the Connectors page. MCP servers get
	// their managed tool instance first (upgrade path), then every unlinked
	// part gets a connector of its own.
	services.DisableReservedNamespaceCollisions(database.GetDB())
	if err := mcpServerService.SyncAllManagedTools(); err != nil {
		slog.Warn("failed to sync MCP server tool instances", "err", err)
	}
	// HTTP connectors defined before their tool types existed get one now, so
	// that a tool instance (base URL, credentials) can be created for them.
	if err := httpConnectorService.EnsureConnectorToolTypes(); err != nil {
		slog.Warn("failed to ensure HTTP connector tool types", "err", err)
	}
	connectorService := services.NewConnectorService(database.GetDB(), services.ConnectorDeps{
		DeleteToolInstance: toolService.DeleteToolInstance,
		DeleteAlertSource:  alertService.DeleteInstanceByID,
		DeleteIntegration:  channelService.DeleteIntegration,
		DeleteMCPServer:    mcpServerService.DeleteMCPServer,
		AfterMutation: func() {
			if err := mcpGateway.Reload(context.Background()); err != nil {
				slog.Warn("gateway MCP reload after connector delete failed", "err", err)
			}
			if handler := slackHandler.Load(); handler != nil {
				handler.ReloadListenerChannels()
			}
		},
	})
	connectorService.SetMCPStatusFetcher(mcpGateway.Status)
	if err := connectorService.Reconcile(); err != nil {
		slog.Warn("failed to reconcile connectors", "err", err)
	}
	apiHandler.SetConnectorService(connectorService)
	mcpOAuth := services.NewMCPOAuthService(database.GetDB(), mcpServerService, func() error {
		return mcpGateway.Reload(context.Background())
	})
	apiHandler.SetMCPOAuthService(mcpOAuth)

	// Initialize auth handler
	authHandler := handlers.NewAuthHandler(jwtAuthMiddleware)

	// Set up HTTP server routes
	mux := http.NewServeMux()
	httpHandler.SetupRoutes(mux)
	apiHandler.SetupRoutes(mux)
	authHandler.SetupRoutes(mux)
	agentWSHandler.SetupRoutes(mux)

	// Wrap all routes with CORS middleware first, then JWT authentication, then request ID
	corsMiddleware := middleware.NewCORSMiddleware() // Allow all origins
	authenticatedHandler := corsMiddleware.Wrap(
		middleware.RequestIDMiddleware(jwtAuthMiddleware.Wrap(mux)))

	// Start HTTP server in goroutine
	httpServer := &http.Server{
		Addr:    fmt.Sprintf(":%d", cfg.HTTPPort),
		Handler: authenticatedHandler,
	}

	go func() {
		slog.Info("starting HTTP server", "port", cfg.HTTPPort)
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("HTTP server error", "err", err)
			os.Exit(1)
		}
	}()

	// Set up graceful shutdown
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, os.Interrupt, syscall.SIGTERM)

	// Handle shutdown in a goroutine
	go func() {
		<-sigChan
		slog.Info("received shutdown signal, cleaning up")

		// Shutdown HTTP server
		slog.Info("shutting down HTTP server")
		if err := httpServer.Close(); err != nil {
			slog.Error("error shutting down HTTP server", "err", err)
		}

		slog.Info("shutdown complete")
		os.Exit(0)
	}()

	slog.Info("Bot is running! Press Ctrl+C to exit.")
	slog.Info("alert webhook endpoint", "url", fmt.Sprintf("http://localhost:%d/webhook/alert/{instance_uuid}", cfg.HTTPPort))
	slog.Info("health check endpoint", "url", fmt.Sprintf("http://localhost:%d/health", cfg.HTTPPort))
	slog.Info("API base URL", "url", fmt.Sprintf("http://localhost:%d/api", cfg.HTTPPort))
	slog.Info("agent WebSocket endpoint", "url", fmt.Sprintf("ws://localhost:%d/ws/agent", cfg.HTTPPort))

	// Create a context for background goroutines
	ctx, ctxCancel := context.WithCancel(context.Background())
	defer ctxCancel()

	// Start retention cleanup service
	retentionService := services.NewRetentionService(filepath.Join(dataDir, "incidents"), database.GetDB())
	go retentionService.StartBackgroundCleanup(ctx)
	slog.Info("retention cleanup service started")

	// Start monitor sweep service: auto-closes incidents whose monitor window
	// has expired so "monitor" doesn't accumulate indefinitely.
	monitorSweepService := services.NewMonitorSweepService(database.GetDB())
	monitorSweepService.SetExtractionKicker(memoryExtractor)
	go monitorSweepService.StartBackgroundSweep(ctx)
	slog.Info("monitor sweep service started")

	// The post-incident memory pass starts before the sweeps queue their
	// first closes; its startup reset ran above.
	go memoryExtractor.Run(ctx)

	// Start the stale incident close ticker. Covers the incidents the monitor
	// sweep cannot reach — those held at "completed" by an alert their source
	// never resolved. The service itself was constructed above, with the API
	// handler wiring.
	go staleCloseService.StartBackgroundSweep(ctx)

	// Mirror git_repo tool instances into /akmatori/repos (read-only in the
	// worker). The state dir (known_hosts, temporary keys) is not mounted
	// into the worker.
	services.NewGitRepoSyncService(database.GetDB(),
		filepath.Join(dataDir, "repos"), filepath.Join(dataDir, "git-state")).Start(ctx)
	slog.Info("git repository mirror service started")

	// Refresh OAuth tokens of remote MCP servers before they expire.
	mcpOAuth.StartRefresher(ctx)
	slog.Info("stale incident close service started")

	// Cron runs report problems through the gateway (events.report_alert),
	// which only writes a queued events row; this loop runs them through the
	// alert correlation gate.
	reportedDispatcher := handlers.NewReportedEventDispatcher(database.GetDB(), alertHandler)
	reportedDispatcher.SetReportChannel(cronRunner.ReportChannel)
	reportedDispatcher.Start(ctx)
	slog.Info("reported alert dispatcher started")

	// Start watching for Slack settings reload requests
	go slackManager.WatchForReloads(ctx)

	// Start the cron runner so scheduled jobs begin ticking. Start is a no-op
	// when called twice; cancellation flows through ctx so SIGTERM shuts the
	// scheduler down cleanly before the HTTP server exits.
	if err := cronRunner.Start(ctx); err != nil {
		slog.Warn("failed to start cron runner", "err", err)
	}

	// Start Slack Socket Mode if enabled
	if slackEnabled {
		if err := slackManager.Start(ctx); err != nil {
			slog.Warn("failed to start Slack", "err", err)
		} else {
			slog.Info("Slack Socket Mode is ACTIVE")
		}
	} else {
		slog.Info("running in API-only mode (Slack disabled)")
	}

	// Keep the main goroutine alive
	for {
		time.Sleep(time.Hour)
	}
}
