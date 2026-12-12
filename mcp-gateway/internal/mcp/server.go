package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/akmatori/mcp-gateway/internal/auth"
)

// ToolHandler is a function that handles a tool call
type ToolHandler func(ctx context.Context, incidentID string, args map[string]interface{}) (interface{}, error)

// ToolDiscoverer provides tool listing and detail capabilities.
type ToolDiscoverer interface {
	ListToolsByType(toolType string) []ToolListItem
	GetToolDetail(toolName string) (*GetToolDetailResult, bool)
	GetAvailableToolTypes() []string
}

// InstanceLookup provides instance information for tool discovery responses.
type InstanceLookup func(toolType string) []ToolDetailInstance

// RunAllowlistSource resolves the tool allowlist of an agent run. It must
// fail closed: any lookup it cannot confirm returns a non-nil empty slice.
type RunAllowlistSource interface {
	RunAllowlist(ctx context.Context, runID, scopeID string) []auth.AllowlistEntry
}

// Server represents an MCP server
type Server struct {
	name           string
	version        string
	tools          map[string]Tool
	handlers       map[string]ToolHandler
	mu             sync.RWMutex
	logger         *log.Logger
	discoverer     ToolDiscoverer
	instanceLookup InstanceLookup
	authorizer     *auth.Authorizer
	runAllowlists  RunAllowlistSource
}

// NewServer creates a new MCP server
func NewServer(name, version string, logger *log.Logger) *Server {
	if logger == nil {
		logger = log.Default()
	}
	return &Server{
		name:     name,
		version:  version,
		tools:    make(map[string]Tool),
		handlers: make(map[string]ToolHandler),
		logger:   logger,
	}
}

// SetDiscoverer sets the tool discoverer for search/detail endpoints.
func (s *Server) SetDiscoverer(d ToolDiscoverer) {
	s.discoverer = d
}

// SetInstanceLookup sets the function used to look up enabled instances by tool type.
func (s *Server) SetInstanceLookup(fn InstanceLookup) {
	s.instanceLookup = fn
}

// SetAuthorizer sets the authorizer used to enforce per-incident tool allowlists.
func (s *Server) SetAuthorizer(a *auth.Authorizer) {
	s.authorizer = a
}

// SetRunAllowlists makes every tool request authorize against the allowlist
// the API stored on the agent run (X-Run-ID), and stops trusting the
// X-Tool-Allowlist header. A request without a running run of its scope gets
// no tools.
func (s *Server) SetRunAllowlists(src RunAllowlistSource) {
	s.runAllowlists = src
}

// allowlistFor returns the allowlist that governs a request and whether one
// is enforced. With a run allowlist source the answer is never nil, so a
// request with no run, no scope or an unknown run is rejected. Without one
// (tests, legacy wiring) the per-incident header allowlist applies, and no
// allowlist means no filtering.
func (s *Server) allowlistFor(ctx context.Context, incidentID string) ([]auth.AllowlistEntry, bool) {
	if s.runAllowlists != nil {
		return s.runAllowlists.RunAllowlist(ctx, RunIDFromContext(ctx), incidentID), true
	}
	if s.authorizer != nil && incidentID != "" {
		return s.authorizer.GetAllowlist(incidentID), true
	}
	return nil, false
}

// registerHeaderAllowlist stores the X-Tool-Allowlist header of the legacy
// wiring. With a run allowlist source the header is ignored.
func (s *Server) registerHeaderAllowlist(r *http.Request, incidentID string) {
	if s.runAllowlists != nil || s.authorizer == nil || incidentID == "" {
		return
	}
	allowlistHeader := r.Header.Get("X-Tool-Allowlist")
	if allowlistHeader == "" {
		return
	}
	var entries []auth.AllowlistEntry
	if err := json.Unmarshal([]byte(allowlistHeader), &entries); err != nil {
		s.logger.Printf("WARN: malformed X-Tool-Allowlist header for incident %s: %v", incidentID, err)
	} else if entries == nil {
		s.logger.Printf("WARN: null X-Tool-Allowlist header for incident %s, ignoring", incidentID)
	} else {
		s.authorizer.SetAllowlist(incidentID, entries)
	}
}

// Tools returns the tools map for external read access.
func (s *Server) Tools() map[string]Tool {
	return s.tools
}

// Mu returns the server's read-write mutex for external synchronization.
func (s *Server) Mu() *sync.RWMutex {
	return &s.mu
}

// RegisterTool registers a tool with its handler
func (s *Server) RegisterTool(tool Tool, handler ToolHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tools[tool.Name] = tool
	s.handlers[tool.Name] = handler
	s.logger.Printf("Registered tool: %s", tool.Name)
}

// UnregisterTool removes a tool and its handler by name.
func (s *Server) UnregisterTool(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tools, name)
	delete(s.handlers, name)
}

// HandleHTTP handles HTTP requests for MCP protocol
// Supports both regular HTTP POST and SSE for streaming
func (s *Server) HandleHTTP(w http.ResponseWriter, r *http.Request) {
	// Extract incident ID from header or query param
	incidentID := r.Header.Get("X-Incident-ID")
	if incidentID == "" {
		incidentID = r.URL.Query().Get("incident_id")
	}

	// Handle SSE endpoint for streaming
	if r.URL.Path == "/sse" || r.Header.Get("Accept") == "text/event-stream" {
		s.handleSSE(w, r, incidentID)
		return
	}

	s.registerHeaderAllowlist(r, incidentID)

	// Handle regular HTTP POST for JSON-RPC
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Limit request body to 10MB to prevent memory exhaustion
	const maxRequestBytes = 10 * 1024 * 1024
	body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBytes))
	if err != nil {
		s.sendHTTPError(w, nil, ParseError, "Failed to read request body", nil)
		return
	}

	var req Request
	if err := json.Unmarshal(body, &req); err != nil {
		s.sendHTTPError(w, nil, ParseError, "Invalid JSON", err.Error())
		return
	}

	resp := s.handleRequest(WithRunID(r.Context(), r.Header.Get(RunIDHeader)), &req, incidentID)
	s.sendHTTPResponse(w, resp)
}

// handleSSE handles Server-Sent Events connection for MCP
func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request, incidentID string) {
	s.registerHeaderAllowlist(r, incidentID)

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "SSE not supported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("Access-Control-Allow-Origin", "*")

	// Send initial connection event
	fmt.Fprintf(w, "event: open\ndata: {\"status\":\"connected\"}\n\n")
	flusher.Flush()

	// Read messages from request body (for stdin-over-HTTP pattern)
	scanner := bufio.NewScanner(r.Body)
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}

		var req Request
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			s.sendSSEError(w, flusher, nil, ParseError, "Invalid JSON", err.Error())
			continue
		}

		resp := s.handleRequest(WithRunID(r.Context(), r.Header.Get(RunIDHeader)), &req, incidentID)
		s.sendSSEResponse(w, flusher, resp)
	}
}

// handleRequest processes a single JSON-RPC request
func (s *Server) handleRequest(ctx context.Context, req *Request, incidentID string) Response {
	if req.JSONRPC != "2.0" {
		return NewErrorResponse(req.ID, InvalidRequest, "Invalid JSON-RPC version", nil)
	}

	switch req.Method {
	case "initialize":
		return s.handleInitialize(req)
	case "initialized":
		// Notification, no response needed
		return Response{}
	case "tools/list":
		return s.handleListTools(ctx, req, incidentID)
	case "tools/call":
		return s.handleCallTool(ctx, req, incidentID)
	case "tools/list_by_type":
		return s.handleListToolsByType(ctx, req, incidentID)
	case "tools/detail":
		return s.handleGetToolDetail(ctx, req, incidentID)
	case "tools/list_types":
		return s.handleListToolTypes(ctx, req, incidentID)
	case "ping":
		return NewResponse(req.ID, map[string]interface{}{})
	default:
		return NewErrorResponse(req.ID, MethodNotFound, fmt.Sprintf("Unknown method: %s", req.Method), nil)
	}
}

// handleInitialize handles the initialize request
func (s *Server) handleInitialize(req *Request) Response {
	result := InitializeResult{
		ProtocolVersion: "2024-11-05",
		Capabilities: ServerCapability{
			Tools: &ToolsCapability{
				ListChanged: false,
			},
		},
		ServerInfo: ServerInfo{
			Name:    s.name,
			Version: s.version,
		},
	}
	return NewResponse(req.ID, result)
}

// handleListTools handles the tools/list request. When an allowlist is active
// for the incident, only tools whose type (namespace) appears in it are listed.
func (s *Server) handleListTools(ctx context.Context, req *Request, incidentID string) Response {
	var authorizedTypes map[string]bool
	if allowlist, ok := s.allowlistFor(ctx, incidentID); ok && allowlist != nil {
		authorizedTypes = allowlistTypes(allowlist)
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	tools := make([]Tool, 0, len(s.tools))
	for _, tool := range s.tools {
		if authorizedTypes != nil {
			toolType, _ := ParseToolName(tool.Name)
			if !authorizedTypes[toolType] {
				continue
			}
		}
		tools = append(tools, tool)
	}

	return NewResponse(req.ID, ListToolsResult{Tools: tools})
}

// handleCallTool handles the tools/call request
func (s *Server) handleCallTool(ctx context.Context, req *Request, incidentID string) Response {
	var params CallToolParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return NewErrorResponse(req.ID, InvalidParams, "Invalid tool call params", err.Error())
	}

	s.mu.RLock()
	handler, exists := s.handlers[params.Name]
	s.mu.RUnlock()

	if !exists {
		return NewErrorResponse(req.ID, MethodNotFound, fmt.Sprintf("Tool not found: %s", params.Name), nil)
	}

	// Inject instance hint into arguments so authorization and tool handlers can use it
	if params.Instance != "" {
		if params.Arguments == nil {
			params.Arguments = make(map[string]interface{})
		}
		if _, exists := params.Arguments["logical_name"]; !exists {
			params.Arguments["logical_name"] = params.Instance
		}
	}

	// Enforce tool allowlist authorization. Every tool type is checked,
	// including MCP proxy tools: their tool type is the server's namespace
	// prefix, which the API binds to skills through a shadow tool instance.
	// Snapshot the allowlist once to avoid TOCTOU races: another request
	// could replace it between authorization and the logical_name injection
	// below.
	if entries, enforced := s.allowlistFor(ctx, incidentID); enforced {
		toolType, _ := ParseToolName(params.Name)
		instanceID := extractInstanceIDFromArgs(params.Arguments)
		logicalName := extractLogicalNameFromArgs(params.Arguments)

		if !auth.IsAuthorizedFromEntries(entries, toolType, instanceID, logicalName) {
			return NewErrorResponse(req.ID, InvalidRequest,
				fmt.Sprintf("Unauthorized: this run is not authorized to use tool %s (incident %q)", params.Name, incidentID),
				nil)
		}

		// When an allowlist is active, remove tool_instance_id from args
		// after authorization to prevent auth/execution mismatch, and
		// inject the matching logical_name so downstream handlers resolve
		// credentials for the exact authorized instance. When no allowlist
		// is set (direct API / debugging path), preserve args as-is so
		// that tool_instance_id is not silently dropped.
		if entries != nil {
			if params.Arguments == nil {
				params.Arguments = make(map[string]interface{})
			}
			if instanceID > 0 && logicalName == "" {
				// Instance ID provided without logical name — inject the
				// logical name from the matching allowlist entry.
				for _, e := range entries {
					if e.InstanceID == instanceID && e.ToolType == toolType && e.LogicalName != "" {
						params.Arguments["logical_name"] = e.LogicalName
						break
					}
				}
			} else if instanceID == 0 && logicalName == "" && !auth.IsCredentiallessNamespace(toolType) {
				// Neither instance ID nor logical name provided — inject the
				// first authorized instance's logical name to prevent fallback
				// to an arbitrary enabled instance that may not be in the allowlist.
				// Skip this for credentialless namespaces (e.g. "incidents"): their
				// type-only allowlist entry is intentionally without credentials,
				// and the handler queries the DB directly without instance routing.
				for _, e := range entries {
					if e.ToolType == toolType && e.LogicalName != "" {
						params.Arguments["logical_name"] = e.LogicalName
						break
					}
				}
			}
			delete(params.Arguments, "tool_instance_id")
		}
	}

	// Create context with timeout
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	s.logger.Printf("Calling tool: %s (incident: %s)", params.Name, incidentID)

	result, err := handler(ctx, incidentID, params.Arguments)
	if err != nil {
		s.logger.Printf("Tool %s failed: %v", params.Name, err)
		return NewResponse(req.ID, CallToolResult{
			Content: []Content{NewTextContent(fmt.Sprintf("Error: %v", err))},
			IsError: true,
		})
	}

	// Convert result to string if needed
	var textResult string
	switch v := result.(type) {
	case string:
		textResult = v
	case []byte:
		textResult = string(v)
	default:
		jsonBytes, err := json.Marshal(result)
		if err != nil {
			textResult = fmt.Sprintf("%v", result)
		} else {
			textResult = string(jsonBytes)
		}
	}

	return NewResponse(req.ID, CallToolResult{
		Content: []Content{NewTextContent(textResult)},
	})
}

// handleListToolsByType handles the tools/list_by_type request
func (s *Server) handleListToolsByType(ctx context.Context, req *Request, incidentID string) Response {
	if s.discoverer == nil {
		return NewErrorResponse(req.ID, InternalError, "Tool discovery not configured", nil)
	}

	var params ListToolsByTypeParams
	if req.Params != nil {
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return NewErrorResponse(req.ID, InvalidParams, "Invalid list params", err.Error())
		}
	}

	if params.ToolType == "" {
		return NewErrorResponse(req.ID, InvalidParams, "tool_type is required", nil)
	}

	results := s.discoverer.ListToolsByType(params.ToolType)

	// Populate instance logical names if lookup is available
	if s.instanceLookup != nil {
		for i := range results {
			instances := s.instanceLookup(results[i].ToolType)
			names := make([]string, 0, len(instances))
			for _, inst := range instances {
				if inst.LogicalName != "" {
					names = append(names, inst.LogicalName)
				}
			}
			results[i].Instances = names
		}
	}

	// Filter by allowlist: only include tools with at least one authorized instance
	allowlist, enforced := s.allowlistFor(ctx, incidentID)
	if enforced && allowlist != nil {
		results = filterToolsByAllowlist(results, allowlist)
	}

	if results == nil {
		results = []ToolListItem{}
	}

	// When no tools found for this type, provide a hint about available types
	var hint string
	if len(results) == 0 {
		availableTypes := s.discoverer.GetAvailableToolTypes()
		// Filter by allowlist if present
		if enforced && allowlist != nil {
			availableTypes = filterTypesByAllowlist(availableTypes, allowlist)
		}
		if len(availableTypes) > 0 {
			hint = fmt.Sprintf("No tools found for type '%s'. Available tool types: %s",
				params.ToolType, strings.Join(availableTypes, ", "))
		} else {
			hint = fmt.Sprintf("No tools found for type '%s'. No tool types are available for this incident.", params.ToolType)
		}
	}

	return NewResponse(req.ID, ListToolsByTypeResult{Tools: results, Hint: hint})
}

// handleGetToolDetail handles the tools/detail request
func (s *Server) handleGetToolDetail(ctx context.Context, req *Request, incidentID string) Response {
	if s.discoverer == nil {
		return NewErrorResponse(req.ID, InternalError, "Tool discovery not configured", nil)
	}

	var params GetToolDetailParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return NewErrorResponse(req.ID, InvalidParams, "Invalid detail params", err.Error())
	}

	if params.ToolName == "" {
		return NewErrorResponse(req.ID, InvalidParams, "tool_name is required", nil)
	}

	detail, found := s.discoverer.GetToolDetail(params.ToolName)
	if !found {
		return NewErrorResponse(req.ID, MethodNotFound, fmt.Sprintf("Tool not found: %s", params.ToolName), nil)
	}

	// A tool type outside the allowlist answers like an unknown tool, so its
	// schema is not disclosed.
	allowlist, enforced := s.allowlistFor(ctx, incidentID)
	if enforced && allowlist != nil && !allowlistTypes(allowlist)[detail.ToolType] {
		return NewErrorResponse(req.ID, MethodNotFound, fmt.Sprintf("Tool not found: %s", params.ToolName), nil)
	}

	// Populate instances if lookup is available
	if s.instanceLookup != nil {
		detail.Instances = s.instanceLookup(detail.ToolType)
	}

	// Filter instances by allowlist
	if enforced && allowlist != nil {
		detail.Instances = filterInstancesByAllowlist(detail.Instances, detail.ToolType, allowlist)
	}

	return NewResponse(req.ID, detail)
}

// handleListToolTypes handles the tools/list_types request
func (s *Server) handleListToolTypes(ctx context.Context, req *Request, incidentID string) Response {
	if s.discoverer == nil {
		return NewErrorResponse(req.ID, InternalError, "Tool discovery not configured", nil)
	}

	types := s.discoverer.GetAvailableToolTypes()

	// Filter by allowlist when one is enforced
	if allowlist, enforced := s.allowlistFor(ctx, incidentID); enforced && allowlist != nil {
		types = filterTypesByAllowlist(types, allowlist)
	}

	if types == nil {
		types = []string{}
	}

	return NewResponse(req.ID, ListToolTypesResult{Types: types})
}

// sendHTTPResponse sends a JSON-RPC response over HTTP
func (s *Server) sendHTTPResponse(w http.ResponseWriter, resp Response) {
	// Skip empty responses (for notifications)
	if resp.JSONRPC == "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// sendHTTPError sends an error response over HTTP
func (s *Server) sendHTTPError(w http.ResponseWriter, id interface{}, code int, message string, data interface{}) {
	resp := NewErrorResponse(id, code, message, data)
	s.sendHTTPResponse(w, resp)
}

// sendSSEResponse sends a JSON-RPC response over SSE
func (s *Server) sendSSEResponse(w http.ResponseWriter, flusher http.Flusher, resp Response) {
	// Skip empty responses
	if resp.JSONRPC == "" {
		return
	}

	data, _ := json.Marshal(resp)
	fmt.Fprintf(w, "event: message\ndata: %s\n\n", data)
	flusher.Flush()
}

// sendSSEError sends an error response over SSE
func (s *Server) sendSSEError(w http.ResponseWriter, flusher http.Flusher, id interface{}, code int, message string, data interface{}) {
	resp := NewErrorResponse(id, code, message, data)
	s.sendSSEResponse(w, flusher, resp)
}

// ParseToolName parses a tool name into namespace (tool type) and action.
// Splits on the last dot so multi-segment namespaces work correctly:
//
//	"ssh.execute_command"       -> ("ssh", "execute_command")
//	"ext.github.create_issue"  -> ("ext.github", "create_issue")
func ParseToolName(name string) (namespace, action string) {
	idx := strings.LastIndex(name, ".")
	if idx >= 0 {
		return name[:idx], name[idx+1:]
	}
	return "", name
}

// extractInstanceIDFromArgs extracts the optional tool_instance_id from tool arguments.
func extractInstanceIDFromArgs(args map[string]interface{}) uint {
	if v, ok := args["tool_instance_id"].(float64); ok && v > 0 {
		return uint(v)
	}
	return 0
}

// extractLogicalNameFromArgs extracts the optional logical_name from tool arguments.
func extractLogicalNameFromArgs(args map[string]interface{}) string {
	if v, ok := args["logical_name"].(string); ok {
		return v
	}
	return ""
}

// allowlistTypes returns the set of tool types named by any allowlist entry
// (type-only entries included).
func allowlistTypes(allowlist []auth.AllowlistEntry) map[string]bool {
	types := make(map[string]bool, len(allowlist))
	for _, e := range allowlist {
		types[e.ToolType] = true
	}
	return types
}

// filterTypesByAllowlist keeps only the tool types named in the allowlist.
func filterTypesByAllowlist(types []string, allowlist []auth.AllowlistEntry) []string {
	authorizedTypes := allowlistTypes(allowlist)
	var filtered []string
	for _, t := range types {
		if authorizedTypes[t] {
			filtered = append(filtered, t)
		}
	}
	return filtered
}

// filterToolsByAllowlist removes tools that have no authorized instances.
// A tool is kept only if an allowlist entry matches its tool type.
func filterToolsByAllowlist(results []ToolListItem, allowlist []auth.AllowlistEntry) []ToolListItem {
	authorizedTypes := allowlistTypes(allowlist)

	filtered := make([]ToolListItem, 0, len(results))
	for _, item := range results {
		if !authorizedTypes[item.ToolType] {
			continue
		}
		// Also filter the instance names to only authorized ones
		if len(item.Instances) > 0 {
			// Type-only entry (no InstanceID, no LogicalName) authorizes all instances,
			// but only for credentialless namespaces. For credentialed tools a type-only
			// entry cannot pinpoint an instance, so it must not expose all instances.
			typeOnly := false
			if auth.IsCredentiallessNamespace(item.ToolType) {
				for _, e := range allowlist {
					if e.ToolType == item.ToolType && e.InstanceID == 0 && e.LogicalName == "" {
						typeOnly = true
						break
					}
				}
			}
			if !typeOnly {
				authorizedNames := make([]string, 0)
				for _, name := range item.Instances {
					for _, e := range allowlist {
						if e.ToolType == item.ToolType && e.LogicalName == name {
							authorizedNames = append(authorizedNames, name)
							break
						}
					}
				}
				item.Instances = authorizedNames
			}
		}
		filtered = append(filtered, item)
	}
	return filtered
}

// filterInstancesByAllowlist filters tool detail instances to only those in the allowlist.
func filterInstancesByAllowlist(instances []ToolDetailInstance, toolType string, allowlist []auth.AllowlistEntry) []ToolDetailInstance {
	filtered := make([]ToolDetailInstance, 0, len(instances))
	for _, inst := range instances {
		for _, e := range allowlist {
			if e.ToolType != toolType {
				continue
			}
			// Type-only entry (no InstanceID, no LogicalName) authorizes all instances
			// of this type, but only for credentialless namespaces.
			if e.InstanceID == 0 && e.LogicalName == "" && auth.IsCredentiallessNamespace(toolType) {
				filtered = append(filtered, inst)
				break
			}
			if e.InstanceID == inst.ID || (e.LogicalName != "" && e.LogicalName == inst.LogicalName) {
				filtered = append(filtered, inst)
				break
			}
		}
	}
	return filtered
}
