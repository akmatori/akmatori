package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
)

// JSON-RPC 2.0 message types for MCP protocol

// Request represents a JSON-RPC 2.0 request
type Request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      interface{}     `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// Response represents a JSON-RPC 2.0 response
type Response struct {
	JSONRPC string      `json:"jsonrpc"`
	ID      interface{} `json:"id,omitempty"`
	Result  interface{} `json:"result,omitempty"`
	Error   *Error      `json:"error,omitempty"`
}

// Error represents a JSON-RPC 2.0 error
type Error struct {
	Code    int         `json:"code"`
	Message string      `json:"message"`
	Data    interface{} `json:"data,omitempty"`
}

// Standard JSON-RPC error codes
const (
	ParseError     = -32700
	InvalidRequest = -32600
	MethodNotFound = -32601
	InvalidParams  = -32602
	InternalError  = -32603
)

// MCP-specific message types

// InitializeParams represents the initialize request params
type InitializeParams struct {
	ProtocolVersion string           `json:"protocolVersion"`
	Capabilities    ClientCapability `json:"capabilities"`
	ClientInfo      ClientInfo       `json:"clientInfo"`
}

// ClientCapability represents client capabilities
type ClientCapability struct {
	Roots    *RootsCapability    `json:"roots,omitempty"`
	Sampling *SamplingCapability `json:"sampling,omitempty"`
}

// RootsCapability represents roots capability
type RootsCapability struct {
	ListChanged bool `json:"listChanged,omitempty"`
}

// SamplingCapability represents sampling capability
type SamplingCapability struct{}

// ClientInfo represents client information
type ClientInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// InitializeResult represents the initialize response
type InitializeResult struct {
	ProtocolVersion string           `json:"protocolVersion"`
	Capabilities    ServerCapability `json:"capabilities"`
	ServerInfo      ServerInfo       `json:"serverInfo"`
}

// ServerCapability represents server capabilities
type ServerCapability struct {
	Tools *ToolsCapability `json:"tools,omitempty"`
}

// ToolsCapability represents tools capability
type ToolsCapability struct {
	ListChanged bool `json:"listChanged,omitempty"`
}

// ServerInfo represents server information
type ServerInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// Tool represents an MCP tool definition
type Tool struct {
	Name        string      `json:"name"`
	Description string      `json:"description,omitempty"`
	InputSchema InputSchema `json:"inputSchema"`
}

// InputSchema represents JSON schema for tool parameters.
//
// Built-in tools fill the typed fields. A schema decoded from JSON (an
// external MCP server's tools/list) also keeps its original bytes in raw, and
// those bytes are what it encodes to: the typed fields cover only a small part
// of JSON Schema (no type unions, anyOf, nested properties, numeric enums,
// ...), and the agent must see the server's schema unchanged.
type InputSchema struct {
	Type       string              `json:"type"`
	Properties map[string]Property `json:"properties,omitempty"`
	Required   []string            `json:"required,omitempty"`

	raw json.RawMessage
}

// inputSchemaFields has the typed fields of InputSchema without its JSON
// methods.
type inputSchemaFields struct {
	Type       string              `json:"type"`
	Properties map[string]Property `json:"properties,omitempty"`
	Required   []string            `json:"required,omitempty"`
}

// UnmarshalJSON keeps the original schema object and fills the typed fields
// where their Go types fit. A value the typed fields cannot hold (a type
// array, a numeric enum, ...) is left out of them; it is not an error, because
// it is valid JSON Schema.
func (s *InputSchema) UnmarshalJSON(data []byte) error {
	var f inputSchemaFields
	if err := json.Unmarshal(data, &f); err != nil {
		var typeErr *json.UnmarshalTypeError
		if !errors.As(err, &typeErr) {
			return err
		}
		// encoding/json skips the field that does not fit and decodes the
		// rest, so f holds every field that fits.
	}
	*s = InputSchema{Type: f.Type, Properties: f.Properties, Required: f.Required}
	if trimmed := bytes.TrimSpace(data); len(trimmed) > 0 && trimmed[0] == '{' {
		s.raw = append(json.RawMessage(nil), trimmed...)
	}
	return nil
}

// MarshalJSON writes the original schema when there is one, else the typed
// fields. A schema without a type (an upstream tool with no inputSchema, or
// one that is not an object) is written as "object": MCP requires an object
// schema, and clients may refuse a tools/list with "type": "".
func (s InputSchema) MarshalJSON() ([]byte, error) {
	if len(s.raw) > 0 {
		return s.raw, nil
	}
	f := inputSchemaFields{Type: s.Type, Properties: s.Properties, Required: s.Required}
	if f.Type == "" {
		f.Type = "object"
	}
	return json.Marshal(f)
}

// Property represents a property in JSON schema
type Property struct {
	Type        string      `json:"type"`
	Description string      `json:"description,omitempty"`
	Items       *Items      `json:"items,omitempty"`
	Enum        []string    `json:"enum,omitempty"`
	Default     interface{} `json:"default,omitempty"`
}

// Items represents array items schema
type Items struct {
	Type string `json:"type"`
}

// ListToolsResult represents tools/list response
type ListToolsResult struct {
	Tools []Tool `json:"tools"`
}

// CallToolParams represents tools/call request params
type CallToolParams struct {
	Name      string                 `json:"name"`
	Arguments map[string]interface{} `json:"arguments,omitempty"`
	Instance  string                 `json:"instance,omitempty"` // logical name hint from gateway_call
}

// CallToolResult represents tools/call response
type CallToolResult struct {
	Content []Content `json:"content"`
	IsError bool      `json:"isError,omitempty"`
}

// Content represents tool result content (text or resource types per MCP spec)
type Content struct {
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	Resource *Resource `json:"resource,omitempty"`
}

// Resource represents an embedded resource in MCP content (type: "resource")
type Resource struct {
	URI      string `json:"uri,omitempty"`
	Name     string `json:"name,omitempty"`
	Title    string `json:"title,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
	Text     string `json:"text,omitempty"`
}

// ExtractText returns the text content from either a text or resource content item.
func (c Content) ExtractText() string {
	if c.Text != "" {
		return c.Text
	}
	if c.Resource != nil {
		return c.Resource.Text
	}
	return ""
}

// NewTextContent creates a text content response
func NewTextContent(text string) Content {
	return Content{
		Type: "text",
		Text: text,
	}
}

// NewResponse creates a successful JSON-RPC response
func NewResponse(id interface{}, result interface{}) Response {
	return Response{
		JSONRPC: "2.0",
		ID:      id,
		Result:  result,
	}
}

// ListToolsByTypeParams represents tools/list_by_type request params
type ListToolsByTypeParams struct {
	ToolType string `json:"tool_type"`
}

// ToolListItem represents a single tool in list results (compact)
type ToolListItem struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	ToolType    string   `json:"tool_type"`
	Instances   []string `json:"instances,omitempty"` // logical names of enabled instances
}

// ListToolsByTypeResult represents tools/list_by_type response
type ListToolsByTypeResult struct {
	Tools []ToolListItem `json:"tools"`
	Hint  string         `json:"hint,omitempty"`
}

// GetToolDetailParams represents tools/detail request params
type GetToolDetailParams struct {
	ToolName string `json:"tool_name"`
}

// ToolDetailInstance represents an instance in tool detail response
type ToolDetailInstance struct {
	ID          uint   `json:"id"`
	LogicalName string `json:"logical_name"`
	Name        string `json:"name"`
}

// GetToolDetailResult represents tools/detail response
type GetToolDetailResult struct {
	Name        string               `json:"name"`
	Description string               `json:"description"`
	ToolType    string               `json:"tool_type"`
	InputSchema InputSchema          `json:"input_schema"`
	Instances   []ToolDetailInstance `json:"instances,omitempty"`
}

// ListToolTypesResult represents tools/list_types response
type ListToolTypesResult struct {
	Types []string `json:"types"`
}

// NewErrorResponse creates an error JSON-RPC response
func NewErrorResponse(id interface{}, code int, message string, data interface{}) Response {
	return Response{
		JSONRPC: "2.0",
		ID:      id,
		Error: &Error{
			Code:    code,
			Message: message,
			Data:    data,
		},
	}
}
