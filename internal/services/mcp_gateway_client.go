package services

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/akmatori/akmatori/internal/database"
)

// MCPGatewayClient talks to the MCP gateway's internal admin endpoints for
// remote MCP servers. The gateway listens only on the internal network.
type MCPGatewayClient struct {
	baseURL string
	http    *http.Client
}

// NewMCPGatewayClient creates a client for the gateway at baseURL.
func NewMCPGatewayClient(baseURL string) *MCPGatewayClient {
	// No redirects: a test body can carry secrets, and a 307/308 would
	// send it again to the redirect target.
	return &MCPGatewayClient{baseURL: baseURL, http: &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

// MCPTestRequest is the body of a connection test. With ID set and URL
// empty, the gateway uses the stored URL and auth; with ID and URL set, the
// stored auth is used when AuthConfig is nil.
type MCPTestRequest struct {
	ID         uint           `json:"id,omitempty"`
	URL        string         `json:"url,omitempty"`
	Transport  string         `json:"transport,omitempty"`
	AuthConfig database.JSONB `json:"auth_config,omitempty"`
}

// MCPTestTool is one tool a test connection discovered.
type MCPTestTool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// MCPTestResult is the gateway's answer to a connection test.
type MCPTestResult struct {
	OK              bool              `json:"ok"`
	ServerInfo      map[string]string `json:"server_info,omitempty"`
	ProtocolVersion string            `json:"protocol_version,omitempty"`
	Tools           []MCPTestTool     `json:"tools,omitempty"`
	Error           string            `json:"error,omitempty"`
	AuthRequired    bool              `json:"auth_required,omitempty"`
	WWWAuthenticate string            `json:"www_authenticate,omitempty"`
	StatusCode      int               `json:"status_code,omitempty"`
}

// Test opens a throwaway connection through the gateway (same network
// policy as real calls) and lists the server's tools.
func (c *MCPGatewayClient) Test(ctx context.Context, req MCPTestRequest) (*MCPTestResult, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/mcp-servers/test", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("MCP gateway unreachable: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("MCP gateway test returned %d: %s", resp.StatusCode, truncateBytes(raw, 300))
	}
	var out MCPTestResult
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode MCP gateway test result: %w", err)
	}
	return &out, nil
}

// Status returns the gateway's view of every loaded MCP server.
func (c *MCPGatewayClient) Status(ctx context.Context) (map[uint]MCPServerRuntimeStatus, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/mcp-servers/status", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("MCP gateway unreachable: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("MCP gateway status returned %d", resp.StatusCode)
	}
	var body struct {
		Servers []MCPServerRuntimeStatus `json:"servers"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&body); err != nil {
		return nil, fmt.Errorf("decode MCP gateway status: %w", err)
	}
	out := make(map[uint]MCPServerRuntimeStatus, len(body.Servers))
	for _, s := range body.Servers {
		out[s.ID] = s
	}
	return out, nil
}

// GatewayToolParam is one parameter of a registered gateway tool, reduced to
// what the connected-tools skill shows: a type label, the enum values and the
// array item type.
type GatewayToolParam struct {
	Type        string   `json:"type"`
	Description string   `json:"description,omitempty"`
	Enum        []string `json:"enum,omitempty"`
	Items       *struct {
		Type string `json:"type"`
	} `json:"items,omitempty"`
}

// UnmarshalJSON accepts any JSON Schema of an external MCP server: a type
// array (["string","null"]) or an anyOf / oneOf of simple types becomes
// "string|null", and enum values that are not strings are kept as their JSON
// text. Parts that do not fit are left out; they are never an error, so one
// rich schema cannot hide a server's functions from the skill.
func (p *GatewayToolParam) UnmarshalJSON(data []byte) error {
	var raw struct {
		Type        json.RawMessage   `json:"type"`
		Description json.RawMessage   `json:"description"`
		Enum        []json.RawMessage `json:"enum"`
		Items       json.RawMessage   `json:"items"`
		AnyOf       []json.RawMessage `json:"anyOf"`
		OneOf       []json.RawMessage `json:"oneOf"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		var typeErr *json.UnmarshalTypeError
		if !errors.As(err, &typeErr) {
			return err
		}
	}
	*p = GatewayToolParam{Type: schemaTypeLabel(raw.Type, raw.AnyOf, raw.OneOf)}
	_ = json.Unmarshal(raw.Description, &p.Description)
	for _, v := range raw.Enum {
		var s string
		if !bytes.Equal(bytes.TrimSpace(v), []byte("null")) && json.Unmarshal(v, &s) == nil {
			p.Enum = append(p.Enum, s)
		} else {
			p.Enum = append(p.Enum, string(bytes.TrimSpace(v)))
		}
	}
	var items struct {
		Type  json.RawMessage   `json:"type"`
		AnyOf []json.RawMessage `json:"anyOf"`
		OneOf []json.RawMessage `json:"oneOf"`
	}
	if len(raw.Items) > 0 && json.Unmarshal(raw.Items, &items) == nil {
		if t := schemaTypeLabel(items.Type, items.AnyOf, items.OneOf); t != "" {
			p.Items = &struct {
				Type string `json:"type"`
			}{Type: t}
		}
	}
	return nil
}

// schemaTypeLabel renders a JSON Schema "type" (a string or an array of
// strings), or else the types of anyOf / oneOf branches, as "a|b".
func schemaTypeLabel(typ json.RawMessage, anyOf, oneOf []json.RawMessage) string {
	var one string
	if json.Unmarshal(typ, &one) == nil {
		return one
	}
	var many []string
	if json.Unmarshal(typ, &many) == nil {
		return strings.Join(many, "|")
	}
	branches := anyOf
	if len(branches) == 0 {
		branches = oneOf
	}
	var labels []string
	for _, b := range branches {
		var branch struct {
			Type json.RawMessage `json:"type"`
		}
		if json.Unmarshal(b, &branch) != nil {
			return ""
		}
		t := schemaTypeLabel(branch.Type, nil, nil)
		if t == "" {
			return ""
		}
		labels = append(labels, t)
	}
	return strings.Join(labels, "|")
}

// GatewayTool is one registered gateway tool with its input schema.
type GatewayTool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	InputSchema struct {
		Properties map[string]GatewayToolParam `json:"properties,omitempty"`
		Required   []string                    `json:"required,omitempty"`
	} `json:"input_schema"`
}

// NamespaceTools lists the tools the gateway has registered for one
// namespace (MCP server prefix or HTTP connector), with input schemas.
func (c *MCPGatewayClient) NamespaceTools(ctx context.Context, namespace string) ([]GatewayTool, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/registry/tools?namespace="+url.QueryEscape(namespace), nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("MCP gateway unreachable: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("MCP gateway registry returned %d", resp.StatusCode)
	}
	var body struct {
		Tools []GatewayTool `json:"tools"`
	}
	// One namespace is one MCP server, whose tools/list the gateway caps at
	// 10 MiB and serves with the schemas unchanged; JSON escaping of <, > and
	// & can grow it, so leave room above that cap.
	if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(&body); err != nil {
		return nil, fmt.Errorf("decode MCP gateway registry: %w", err)
	}
	return body.Tools, nil
}

// Reload asks the gateway to reload MCP server registrations.
func (c *MCPGatewayClient) Reload(ctx context.Context) error {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/reload/mcp-servers", nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(httpReq)
	if err != nil {
		return fmt.Errorf("gateway MCP reload request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("gateway MCP reload returned status %d", resp.StatusCode)
	}
	return nil
}

func truncateBytes(b []byte, n int) string {
	if len(b) <= n {
		return string(b)
	}
	return string(b[:n]) + "…"
}
