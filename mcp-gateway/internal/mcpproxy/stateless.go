package mcpproxy

// MCP revision 2026-07-28 ("stateless"): no initialize handshake and no
// session. Every request carries the client's protocol version, info and
// capabilities in params._meta, and Mcp-Method / Mcp-Name headers mirror the
// body. `server/discover` replaces initialize (and ping), and tool-list
// changes come through a `subscriptions/listen` stream.
//
// The gateway starts with initialize as before, so servers of every earlier
// revision see no change. Only a server that rejects initialize (or answers it
// with the stateless revision) is asked with server/discover. This follows
// pi-mcp 1.9.1 (`@earendil-works/pi-mcp`, client.js and protocol/*.js).

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/akmatori/mcp-gateway/internal/mcp"
)

// StatelessProtocolVersion is the stateless MCP revision.
const StatelessProtocolVersion = "2026-07-28"

// Error codes only servers of the stateless revision send: header mismatch,
// missing required client capability, unsupported protocol version.
const headerMismatchErrorCode = -32020

var statelessErrorCodes = map[int]bool{headerMismatchErrorCode: true, -32021: true, -32022: true}

// discoverAfterUnknownRejection bounds server/discover after an initialize
// rejection that does not prove a stateless server: an older server that
// ignores the request must not hold up the original error.
const discoverAfterUnknownRejection = 10 * time.Second

// gatewayClientInfo is the client identity sent in initialize and in the
// stateless request metadata.
var gatewayClientInfo = map[string]string{"name": "akmatori-gateway", "version": "1.0.0"}

// RPCError is a JSON-RPC error answer from the server.
type RPCError struct {
	Code    int
	Message string
}

func (e *RPCError) Error() string {
	return fmt.Sprintf("%s (code %d)", e.Message, e.Code)
}

// errStatelessInitialize: the server answered initialize with the stateless
// revision, which has no handshake.
var errStatelessInitialize = errors.New("MCP server answered initialize with the stateless protocol revision")

// connectMCP opens a connection: initialize first; when the server rejects it,
// server/discover on the stateless revision.
func connectMCP(ctx context.Context, conn *MCPConnection) error {
	initErr := initialize(ctx, conn)
	if initErr == nil {
		return nil
	}
	rejection := initializeRejection(initErr)
	if rejection == "" {
		return initErr
	}
	dctx := ctx
	if rejection == "unknown" {
		var cancel context.CancelFunc
		dctx, cancel = context.WithTimeout(ctx, discoverAfterUnknownRejection)
		defer cancel()
	}
	discoverErr := discover(dctx, conn)
	if discoverErr == nil {
		conn.log().Info("MCP server rejected initialize; using the stateless revision",
			"protocol_version", StatelessProtocolVersion, "initialize_error", initErr)
		return nil
	}
	resetToLegacy(conn)
	var httpErr *HTTPStatusError
	if errors.As(discoverErr, &httpErr) && httpErr.StatusCode == http.StatusUnauthorized {
		// The server answered initialize and wants a sign-in for discover:
		// report the 401 (and its WWW-Authenticate) so the UI offers sign-in.
		return fmt.Errorf("server/discover: %w", discoverErr)
	}
	var rpcErr *RPCError
	if rejection == "stateless" && errors.As(discoverErr, &rpcErr) {
		// A stateless server answered discover with an error (sign-in
		// required, say): that error is the one to show.
		return fmt.Errorf("server/discover: %w", discoverErr)
	}
	return fmt.Errorf("%w (server/discover also failed: %v)", initErr, discoverErr)
}

// initializeRejection tells what a failed initialize says about the server:
// "stateless" for an error code only that revision uses, "unknown" for other
// answered rejections (a JSON-RPC error, or HTTP 400), "" for failures that
// are no answer (network, timeout, auth, 5xx).
func initializeRejection(err error) string {
	if errors.Is(err, errStatelessInitialize) {
		return "stateless"
	}
	var rpcErr *RPCError
	if errors.As(err, &rpcErr) {
		if statelessErrorCodes[rpcErr.Code] {
			return "stateless"
		}
		return "unknown"
	}
	var httpErr *HTTPStatusError
	if errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusBadRequest {
		if e := jsonRPCErrorIn(httpErr.Body); e != nil && statelessErrorCodes[e.Code] {
			return "stateless"
		}
		return "unknown"
	}
	return ""
}

// resetToLegacy undoes discover's state after it failed.
func resetToLegacy(conn *MCPConnection) {
	conn.mu.Lock()
	conn.stateless = false
	conn.protocolVersion = ""
	conn.mu.Unlock()
}

// discover switches the connection to the stateless revision and asks the
// server what it offers.
func discover(ctx context.Context, conn *MCPConnection) error {
	conn.mu.Lock()
	conn.stateless = true
	conn.sessionID = "" // a server that answered initialize may have started one
	conn.protocolVersion = StatelessProtocolVersion
	conn.mu.Unlock()

	resp, err := conn.sendHTTPRequest(ctx, "server/discover", nil, nil)
	if err != nil {
		return err
	}
	if resp.Error != nil {
		return &RPCError{Code: resp.Error.Code, Message: resp.Error.Message}
	}
	var result struct {
		SupportedVersions []string                   `json:"supportedVersions"`
		Capabilities      map[string]json.RawMessage `json:"capabilities"`
		Meta              map[string]json.RawMessage `json:"_meta"`
	}
	raw, _ := json.Marshal(resp.Result)
	if err := json.Unmarshal(raw, &result); err != nil || result.SupportedVersions == nil || result.Capabilities == nil {
		return fmt.Errorf("invalid server/discover result")
	}
	supported := false
	for _, v := range result.SupportedVersions {
		if v == StatelessProtocolVersion {
			supported = true
		}
	}
	if !supported {
		return fmt.Errorf("server/discover: server supports %v, not %s", result.SupportedVersions, StatelessProtocolVersion)
	}
	var info ServerInfo
	if b, ok := result.Meta["io.modelcontextprotocol/serverInfo"]; ok {
		_ = json.Unmarshal(b, &info)
	}
	_, listChanged := result.Capabilities["tools"]
	if listChanged {
		var tools struct {
			ListChanged bool `json:"listChanged"`
		}
		_ = json.Unmarshal(result.Capabilities["tools"], &tools)
		listChanged = tools.ListChanged
	}
	conn.mu.Lock()
	conn.serverInfo = info
	conn.toolsListChanged = listChanged
	conn.mu.Unlock()
	return nil
}

// withStatelessMeta returns params with the stateless request metadata added
// to its _meta, keeping the _meta keys it has.
func withStatelessMeta(params json.RawMessage) (json.RawMessage, error) {
	obj := map[string]interface{}{}
	if len(params) > 0 && string(params) != "null" {
		// UseNumber keeps every number as written (no float64 rounding).
		dec := json.NewDecoder(strings.NewReader(string(params)))
		dec.UseNumber()
		if err := dec.Decode(&obj); err != nil {
			return nil, fmt.Errorf("stateless request params must be an object: %w", err)
		}
	}
	meta, _ := obj["_meta"].(map[string]interface{})
	if meta == nil {
		meta = map[string]interface{}{}
	}
	meta["io.modelcontextprotocol/protocolVersion"] = StatelessProtocolVersion
	meta["io.modelcontextprotocol/clientInfo"] = gatewayClientInfo
	meta["io.modelcontextprotocol/clientCapabilities"] = map[string]interface{}{}
	obj["_meta"] = meta
	return json.Marshal(obj)
}

// standardRequestHeaders: Mcp-Method, and Mcp-Name for the methods that name
// a tool, prompt or resource.
func standardRequestHeaders(method string, params json.RawMessage) map[string]string {
	h := map[string]string{"Mcp-Method": method}
	var p struct {
		Name string `json:"name"`
		URI  string `json:"uri"`
	}
	_ = json.Unmarshal(params, &p)
	switch method {
	case "tools/call", "prompts/get":
		if p.Name != "" {
			h["Mcp-Name"] = encodeHeaderValue(p.Name)
		}
	case "resources/read":
		if p.URI != "" {
			h["Mcp-Name"] = encodeHeaderValue(p.URI)
		}
	}
	return h
}

var base64Sentinel = regexp.MustCompile(`(?s)^=\?base64\?.*\?=$`)

// encodeHeaderValue: the value as is when it is printable ASCII without
// leading or trailing whitespace, else Base64 of its UTF-8 as =?base64?…?=.
func encodeHeaderValue(v string) string {
	plain := v == strings.TrimSpace(v) && !base64Sentinel.MatchString(v)
	for i := 0; plain && i < len(v); i++ {
		plain = v[i] >= 0x20 && v[i] <= 0x7e
	}
	if plain {
		return v
	}
	return "=?base64?" + base64.StdEncoding.EncodeToString([]byte(v)) + "?="
}

// jsonRPCErrorIn returns the JSON-RPC error in an HTTP error body, which
// servers on the stateless revision send with 4xx statuses.
func jsonRPCErrorIn(body string) *mcp.Error {
	var msg struct {
		JSONRPC string                     `json:"jsonrpc"`
		Error   map[string]json.RawMessage `json:"error"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(body)), &msg) != nil || msg.JSONRPC != "2.0" || msg.Error == nil {
		return nil
	}
	var e mcp.Error
	var code float64
	if json.Unmarshal(msg.Error["code"], &code) != nil || json.Unmarshal(msg.Error["message"], &e.Message) != nil {
		return nil
	}
	e.Code = int(code)
	return &e
}

// checkStatelessResult refuses a missing or non-object result, and results
// that ask for more (input_required or an extension result type): the
// gateway has no user to ask.
func checkStatelessResult(method string, result interface{}) error {
	raw, _ := result.(json.RawMessage)
	var obj map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &obj) != nil || obj == nil {
		return fmt.Errorf("invalid MCP %s result: not an object", method)
	}
	rt, has := obj["resultType"]
	if !has {
		return nil
	}
	var resultType string
	if err := json.Unmarshal(rt, &resultType); err != nil {
		return fmt.Errorf("unsupported MCP %s result type: %s", method, rt)
	}
	switch resultType {
	case "complete":
		return nil
	case "input_required":
		return fmt.Errorf("MCP %s result asks for input, which the gateway cannot provide", method)
	}
	return fmt.Errorf("unsupported MCP %s result type: %s", method, resultType)
}

// --- x-mcp-header: tool arguments mirrored into Mcp-Param-* headers ---

const headerAnnotation = "x-mcp-header"
const maxSchemaDepth = 64

var headerToken = regexp.MustCompile("^[!#$%&'*+\\-.^_`|~0-9A-Za-z]+$")

// Keywords whose values are instance data, not schemas.
var dataKeywords = map[string]bool{"const": true, "default": true, "enum": true, "examples": true}

type headerBinding struct {
	path   []string
	header string
}

// toolHeaderBindings reads a tool's x-mcp-header annotations. They are valid
// only on string, integer and boolean properties reached from the schema root
// through `properties` alone, with token names unique ignoring case. A tool
// with an invalid annotation must be left out (error).
func toolHeaderBindings(schema json.RawMessage) ([]headerBinding, error) {
	var root map[string]interface{}
	if err := json.Unmarshal(schema, &root); err != nil {
		return nil, nil // not an object schema: no annotations to honour
	}
	var bindings []headerBinding
	seen := map[string]bool{}
	var problem error

	var visit func(node interface{}, path []string, depth int)
	visit = func(node interface{}, path []string, depth int) {
		if problem != nil || depth > maxSchemaDepth {
			return
		}
		if arr, ok := node.([]interface{}); ok {
			for _, item := range arr {
				visit(item, nil, depth+1)
			}
			return
		}
		obj, ok := node.(map[string]interface{})
		if !ok {
			return
		}
		if h, has := obj[headerAnnotation]; has {
			if path == nil {
				problem = fmt.Errorf("%s outside of nested properties", headerAnnotation)
				return
			}
			header, err := readHeaderAnnotation(obj, h, seen)
			if err != nil {
				problem = err
				return
			}
			seen[strings.ToLower(header)] = true
			bindings = append(bindings, headerBinding{path: path, header: header})
		}
		for key, value := range obj {
			if key == "properties" && path != nil {
				if props, ok := value.(map[string]interface{}); ok {
					for name, prop := range props {
						visit(prop, append(append([]string(nil), path...), name), depth+1)
					}
					continue
				}
			}
			if key != headerAnnotation && !dataKeywords[key] && !(key == "properties" && path != nil) {
				visit(value, nil, depth+1)
			}
		}
	}

	if props, ok := root["properties"].(map[string]interface{}); ok {
		for name, prop := range props {
			visit(prop, []string{name}, 1)
		}
	}
	for key, value := range root {
		if key == headerAnnotation {
			if problem == nil {
				problem = fmt.Errorf("%s on the schema root", headerAnnotation)
			}
		} else if key != "properties" && !dataKeywords[key] {
			visit(value, nil, 1)
		}
	}
	if problem != nil {
		return nil, problem
	}
	return bindings, nil
}

func readHeaderAnnotation(schema map[string]interface{}, h interface{}, seen map[string]bool) (string, error) {
	header, ok := h.(string)
	if !ok || header == "" {
		return "", fmt.Errorf("%s must be a non-empty string", headerAnnotation)
	}
	if !headerToken.MatchString(header) {
		return "", fmt.Errorf("%s %q is not a valid header name", headerAnnotation, header)
	}
	if seen[strings.ToLower(header)] {
		return "", fmt.Errorf("%s %q is not unique", headerAnnotation, header)
	}
	var types []string
	switch t := schema["type"].(type) {
	case string:
		types = []string{t}
	case []interface{}:
		for _, x := range t {
			if s, ok := x.(string); ok && s != "null" {
				types = append(types, s)
			} else if !ok {
				types = append(types, "")
			}
		}
	}
	if len(types) != 1 || (types[0] != "string" && types[0] != "integer" && types[0] != "boolean") {
		return "", fmt.Errorf("%s %q must be on a string, integer, or boolean property", headerAnnotation, header)
	}
	return header, nil
}

// toolParamHeaders: Mcp-Param-* headers for a tool call. Arguments that are
// absent, null or not primitive get no header.
func toolParamHeaders(bindings []headerBinding, args map[string]interface{}) map[string]string {
	headers := map[string]string{}
	for _, b := range bindings {
		var value interface{} = args
		for _, key := range b.path {
			obj, ok := value.(map[string]interface{})
			if !ok {
				value = nil
				break
			}
			value = obj[key]
		}
		switch v := value.(type) {
		case string:
			headers["Mcp-Param-"+b.header] = encodeHeaderValue(v)
		case bool:
			headers["Mcp-Param-"+b.header] = fmt.Sprint(v)
		case float64:
			// Integral values only, written without an exponent, also past
			// the int64 range (the body carries the same number).
			if v == math.Trunc(v) && !math.IsInf(v, 0) {
				headers["Mcp-Param-"+b.header] = strconv.FormatFloat(v, 'f', -1, 64)
			}
		case int:
			headers["Mcp-Param-"+b.header] = fmt.Sprint(v)
		case int64:
			headers["Mcp-Param-"+b.header] = fmt.Sprint(v)
		case json.Number:
			if _, err := v.Int64(); err == nil {
				headers["Mcp-Param-"+b.header] = v.String()
			}
		}
	}
	return headers
}

// --- subscriptions/listen ---

const (
	listenBaseBackoff = 1 * time.Second
	listenMaxBackoff  = 60 * time.Second
)

// startListen opens a subscriptions/listen stream for a connection on the
// stateless revision whose server announces tools.listChanged, and refreshes
// the instance's tools on each notifications/tools/list_changed. The stream is
// reopened with backoff when it ends, until the connection closes. The
// periodic schema refresh still runs, so a server without the method loses
// nothing.
func (p *MCPConnectionPool) startListen(conn *MCPConnection) {
	conn.mu.Lock()
	if !conn.stateless || !conn.toolsListChanged || conn.closed || conn.listenCancel != nil {
		conn.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	conn.listenCancel = cancel
	conn.mu.Unlock()

	go func() {
		backoff := listenBaseBackoff
		for {
			opened := time.Now()
			err := conn.listen(ctx, func() { p.refreshFromListen(ctx, conn) })
			if ctx.Err() != nil {
				return
			}
			if listenRefusedForGood(err) {
				// The server does not offer the method: periodic refresh only.
				conn.log().Info("subscriptions/listen refused; tool list follows the periodic refresh", "error", err)
				return
			}
			if time.Since(opened) > listenMaxBackoff {
				backoff = listenBaseBackoff // the stream was up for a while
			}
			conn.log().Debug("subscriptions/listen stream ended; reopening", "error", err, "backoff", backoff)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff = nextBackoff(backoff, listenMaxBackoff)
		}
	}()
}

// listenRefusedForGood: the server answered that it does not offer
// subscriptions/listen (method not found, or the endpoint refuses the
// method). Other errors (5xx, network, a temporary JSON-RPC error) retry.
func listenRefusedForGood(err error) bool {
	var rpcErr *RPCError
	if errors.As(err, &rpcErr) {
		return rpcErr.Code == mcp.MethodNotFound
	}
	var httpErr *HTTPStatusError
	if errors.As(err, &httpErr) {
		return httpErr.StatusCode == http.StatusNotFound || httpErr.StatusCode == http.StatusMethodNotAllowed
	}
	return false
}

// refreshFromListen re-lists the connection's tools after
// notifications/tools/list_changed. It runs under the listener's context, so
// closing the connection stops it, and refreshConn publishes only while the
// connection is still the instance's current one.
func (p *MCPConnectionPool) refreshFromListen(ctx context.Context, conn *MCPConnection) {
	ctx, cancel := context.WithTimeout(ctx, DefaultConnectTimeout)
	defer cancel()
	if _, err := p.refreshConn(ctx, conn); err != nil && ctx.Err() == nil {
		p.logger.Warn("tool refresh after list_changed failed", "instance_id", conn.instanceID, "error", err)
	}
}

// listen runs one subscriptions/listen request and reads its SSE stream until
// it ends. A JSON-RPC error answer is returned as *RPCError.
func (c *MCPConnection) listen(ctx context.Context, onToolsChanged func()) error {
	id := c.nextRequestID()
	params, _ := json.Marshal(map[string]interface{}{
		"notifications": map[string]interface{}{"toolsListChanged": true},
	})
	params, err := withStatelessMeta(params)
	if err != nil {
		return err
	}
	body, _ := json.Marshal(mcp.Request{JSONRPC: "2.0", ID: id, Method: "subscriptions/listen", Params: params})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.config.URL, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", StatelessProtocolVersion)
	req.Header.Set("Mcp-Method", "subscriptions/listen")
	c.mu.RLock()
	auth := c.auth
	client := c.streamClient
	c.mu.RUnlock()
	auth.apply(req.Header)

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusUnauthorized {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if e := jsonRPCErrorIn(string(b)); e != nil {
			return &RPCError{Code: e.Code, Message: e.Message}
		}
		return &HTTPStatusError{StatusCode: resp.StatusCode, Body: strings.TrimSpace(string(b))}
	}
	if resp.StatusCode != http.StatusOK {
		return statusError(resp)
	}
	mediaType := strings.ToLower(strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0]))
	if mediaType != "text/event-stream" {
		// A plain JSON answer ends the subscription at once (an error, or a
		// result: the server ended it).
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		var msg rpcMessage
		if json.Unmarshal(b, &msg) == nil && msg.Error != nil {
			return &RPCError{Code: msg.Error.Code, Message: msg.Error.Message}
		}
		return fmt.Errorf("subscriptions/listen answered without a stream")
	}

	// A long-lived stream: bound each event, not the stream.
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64<<10), maxListenEventBytes)
	var data []string
	dataBytes := 0
	dispatch := func() error {
		if len(data) == 0 {
			return nil
		}
		payload := strings.Join(data, "\n")
		data, dataBytes = data[:0], 0
		var msg struct {
			rpcMessage
			Params struct {
				RequestID json.RawMessage `json:"requestId"`
			} `json:"params"`
		}
		if json.Unmarshal([]byte(payload), &msg) != nil {
			return nil
		}
		switch {
		case msg.Method == "notifications/tools/list_changed":
			onToolsChanged()
		case msg.Method == "notifications/cancelled" && idMatches(msg.Params.RequestID, id):
			return errSubscriptionEnded // the server ended the subscription
		case msg.Method == "" && idMatches(msg.ID, id):
			if msg.Error != nil {
				return &RPCError{Code: msg.Error.Code, Message: msg.Error.Message}
			}
			return errSubscriptionEnded // ended with a result
		}
		return nil
	}
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		switch {
		case line == "":
			if err := dispatch(); err != nil {
				return err
			}
		case strings.HasPrefix(line, "data:"):
			chunk := strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " ")
			dataBytes += len(chunk) + 1
			if dataBytes > maxListenEventBytes {
				return fmt.Errorf("subscription event exceeds %d bytes", maxListenEventBytes)
			}
			data = append(data, chunk)
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("subscription stream: %w", err)
	}
	if err := dispatch(); err != nil {
		return err
	}
	return fmt.Errorf("subscription stream ended")
}

// maxListenEventBytes bounds one event (and one line) of the listen stream.
const maxListenEventBytes = 1 << 20

var errSubscriptionEnded = errors.New("subscription ended by the server")

func (c *MCPConnection) log() *slog.Logger {
	if c.logger != nil {
		return c.logger
	}
	return slog.Default()
}
