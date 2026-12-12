package main

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/akmatori/mcp-gateway/internal/auth"
	"github.com/akmatori/mcp-gateway/internal/database"
	"github.com/akmatori/mcp-gateway/internal/mcp"
	"github.com/akmatori/mcp-gateway/internal/mcpproxy"
	"github.com/akmatori/mcp-gateway/internal/tools"
	"gorm.io/gorm/logger"
)

const (
	defaultPort = "8080"
	version     = "1.0.0"
)

func main() {
	// Setup structured logging
	handler := slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo})
	slog.SetDefault(slog.New(handler))

	slog.Info("starting MCP Gateway")

	// Get configuration from environment
	port := os.Getenv("MCP_PORT")
	if port == "" {
		port = defaultPort
	}

	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		slog.Error("DATABASE_URL environment variable is required")
		os.Exit(1)
	}

	// Connect to database
	slog.Info("connecting to database")
	if err := database.Connect(databaseURL, logger.Warn); err != nil {
		slog.Error("failed to connect to database", "err", err)
		os.Exit(1)
	}
	slog.Info("database connected")

	// Bridge slog to *log.Logger for internal packages that still accept it
	stdLogger := slog.NewLogLogger(slog.Default().Handler(), slog.LevelInfo)

	// Create MCP server
	server := mcp.NewServer("akmatori-mcp-gateway", version, stdLogger)

	// Register all tools
	registry := tools.NewRegistry(server, stdLogger)
	registry.RegisterAllTools()

	// Register HTTP connector tools from database
	registry.RegisterHTTPConnectors(tools.DefaultHTTPConnectorLoader)

	// Initialize MCP proxy: connection pool + handler for external MCP servers
	proxyPool := mcpproxy.NewPool()
	proxyHandler := mcpproxy.NewProxyHandler(proxyPool, slog.Default())
	registry.SetProxyHandler(proxyHandler)
	mcpProxyLoader := tools.DefaultMCPProxyLoader
	registry.RegisterMCPProxyTools(mcpProxyLoader)

	// Start periodic schema refresh for MCP proxy connections (every 5 min)
	proxyHandler.StartSchemaRefreshLoop(mcpproxy.DefaultSchemaRefreshInterval)

	// Wire up tool discovery (search/detail JSON-RPC methods)
	server.SetDiscoverer(registry)
	server.SetInstanceLookup(tools.BuildInstanceLookup())

	// Tool authorization: every tool request is checked against the allowlist
	// the API stored on the agent run (X-Run-ID). A request with no running
	// run of its scope gets no tools; the X-Tool-Allowlist header is ignored.
	authorizer := auth.NewAuthorizer(1 * time.Hour)
	server.SetAuthorizer(authorizer)
	server.SetRunAllowlists(auth.NewRunAllowlists(database.GetDB(), 10*time.Second))

	// Setup HTTP handlers
	mux := http.NewServeMux()

	// MCP endpoint
	mux.HandleFunc("/mcp", server.HandleHTTP)
	mux.HandleFunc("/mcp/", server.HandleHTTP)

	// SSE endpoint for streaming
	mux.HandleFunc("/sse", server.HandleHTTP)

	// Health check
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"healthy"}`))
	})

	// MCP proxy connections health check
	mux.HandleFunc("/health/mcp-connections", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		statuses := proxyHandler.HealthStatus(r.Context())
		allHealthy := true
		for _, s := range statuses {
			if !s.Connected {
				allHealthy = false
				break
			}
		}
		resp := map[string]interface{}{
			"healthy":     allHealthy,
			"connections": statuses,
			"total":       len(statuses),
		}
		if !allHealthy {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		json.NewEncoder(w).Encode(resp)
	})

	// Reload HTTP connector tools (called by API server after connector CRUD)
	mux.HandleFunc("/reload/http-connectors", internalOnly(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		slog.Info("reloading HTTP connector tools")
		registry.ReloadHTTPConnectors(tools.DefaultHTTPConnectorLoader)
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"reloaded"}`))
	}))

	// Reload MCP proxy tools (called by API server after MCP server config CRUD)
	mux.HandleFunc("/reload/mcp-servers", internalOnly(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		slog.Info("reloading MCP proxy tools")
		registry.ReloadMCPProxyTools(mcpProxyLoader)
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"reloaded"}`))
	}))

	// Test an MCP server config with a throwaway connection (called by the API)
	mux.HandleFunc("/mcp-servers/test", internalOnly(proxyHandler.TestHTTPHandler(tools.LoadStoredMCPServerConfig)))

	// Per-server connection status for every loaded MCP server config
	mux.HandleFunc("/mcp-servers/status", internalOnly(proxyHandler.StatusHTTPHandler()))

	// Registered tools of one namespace with input schemas (the API renders
	// them into the connected-tools skill)
	mux.HandleFunc("/registry/tools", internalOnly(registry.NamespaceToolsHandler()))

	// Tool schemas endpoint
	mux.HandleFunc("/tools", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Access-Control-Allow-Origin", "*")

		if r.Method == "OPTIONS" {
			w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
			w.WriteHeader(http.StatusOK)
			return
		}

		schemas := tools.GetToolSchemas()
		json.NewEncoder(w).Encode(schemas)
	})

	mux.HandleFunc("/tools/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Access-Control-Allow-Origin", "*")

		if r.Method == "OPTIONS" {
			w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
			w.WriteHeader(http.StatusOK)
			return
		}

		// Extract tool name from path: /tools/{name}
		toolName := strings.TrimPrefix(r.URL.Path, "/tools/")
		toolName = strings.TrimSuffix(toolName, "/")

		if toolName == "" {
			schemas := tools.GetToolSchemas()
			json.NewEncoder(w).Encode(schemas)
			return
		}

		schema, ok := tools.GetToolSchema(toolName)
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]string{"error": "tool not found"})
			return
		}

		json.NewEncoder(w).Encode(schema)
	})

	// Start server
	addr := ":" + port
	slog.Info("MCP Gateway listening", "addr", addr)

	// Graceful shutdown
	go func() {
		sigChan := make(chan os.Signal, 1)
		signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
		<-sigChan
		slog.Info("shutting down")
		authorizer.Stop()
		proxyHandler.GracefulShutdown()
		registry.Stop()
		os.Exit(0)
	}()

	if err := http.ListenAndServe(addr, mux); err != nil {
		slog.Error("server error", "err", err)
		os.Exit(1)
	}
}

// internalOnly refuses requests that came through a reverse proxy. The
// gateway's admin endpoints (reloads, MCP server test and status) are for
// the API on the internal network only; the edge proxy sets forwarding
// headers, so a request carrying them came from outside. Defense in depth
// on top of the proxy, which does not route these paths.
func internalOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("X-Real-IP") != "" || r.Header.Get("Forwarded") != "" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		h(w, r)
	}
}
