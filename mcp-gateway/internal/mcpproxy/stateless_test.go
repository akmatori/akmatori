package mcpproxy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/akmatori/mcp-gateway/internal/mcp"
)

// statelessStub is an MCP server that speaks only the 2026-07-28 revision.
type statelessStub struct {
	t *testing.T

	mu            sync.Mutex
	regionHeader  string // x-mcp-header name of lookup.region
	extraTool     string // a tool added later (list_changed)
	inputRequired bool   // tools/call answers input_required

	initializeAnswer string // "reject" (400 + -32022), "stateless-version", "500"
	discoverCalls    atomic.Int32
	listChanged      chan struct{} // send = push notifications/tools/list_changed
	listening        chan struct{} // closed when a listen stream is open
	listenOnce       sync.Once
	badRequests      []string
}

func newStatelessStub(t *testing.T) *statelessStub {
	return &statelessStub{
		t:                t,
		regionHeader:     "Region",
		initializeAnswer: "reject",
		listChanged:      make(chan struct{}, 1),
		listening:        make(chan struct{}),
	}
}

func (s *statelessStub) fail(format string, args ...interface{}) {
	s.mu.Lock()
	s.badRequests = append(s.badRequests, fmt.Sprintf(format, args...))
	s.mu.Unlock()
}

func rpcResult(w http.ResponseWriter, id interface{}, result interface{}) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{"jsonrpc": "2.0", "id": id, "result": result})
}

func rpcError(w http.ResponseWriter, status int, id interface{}, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]interface{}{"jsonrpc": "2.0", "id": id, "error": map[string]interface{}{"code": code, "message": msg}})
}

func (s *statelessStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID     interface{}     `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if req.Method == "initialize" {
		switch s.initializeAnswer {
		case "stateless-version":
			rpcResult(w, req.ID, map[string]interface{}{"protocolVersion": StatelessProtocolVersion, "serverInfo": map[string]string{"name": "x", "version": "1"}})
		case "500":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			rpcError(w, http.StatusBadRequest, req.ID, -32022, "unsupported protocol version; use server/discover")
		}
		return
	}
	if req.Method == "notifications/initialized" {
		s.fail("notifications/initialized sent to a stateless server")
		w.WriteHeader(http.StatusAccepted)
		return
	}

	// Every stateless request: version header, mirrored method, no session, _meta.
	if got := r.Header.Get("Mcp-Protocol-Version"); got != StatelessProtocolVersion {
		s.fail("%s: Mcp-Protocol-Version %q", req.Method, got)
	}
	if got := r.Header.Get("Mcp-Method"); got != req.Method {
		s.fail("%s: Mcp-Method %q", req.Method, got)
	}
	if r.Header.Get("Mcp-Session-Id") != "" {
		s.fail("%s: sent a session id", req.Method)
	}
	var params struct {
		Meta      map[string]json.RawMessage `json:"_meta"`
		Name      string                     `json:"name"`
		Arguments map[string]interface{}     `json:"arguments"`
		Cursor    string                     `json:"cursor"`
	}
	_ = json.Unmarshal(req.Params, &params)
	if string(params.Meta["io.modelcontextprotocol/protocolVersion"]) != `"`+StatelessProtocolVersion+`"` || params.Meta["io.modelcontextprotocol/clientInfo"] == nil {
		s.fail("%s: missing stateless _meta: %s", req.Method, req.Params)
	}

	s.mu.Lock()
	region, extra, inputRequired := s.regionHeader, s.extraTool, s.inputRequired
	s.mu.Unlock()

	switch req.Method {
	case "server/discover":
		s.discoverCalls.Add(1)
		rpcResult(w, req.ID, map[string]interface{}{
			"supportedVersions": []string{StatelessProtocolVersion},
			"capabilities":      map[string]interface{}{"tools": map[string]bool{"listChanged": true}},
			"_meta":             map[string]interface{}{"io.modelcontextprotocol/serverInfo": map[string]string{"name": "stateless-stub", "version": "2.0"}},
		})
	case "tools/list":
		if params.Cursor == "" {
			rpcResult(w, req.ID, map[string]interface{}{
				"tools": []interface{}{
					map[string]interface{}{"name": "lookup", "inputSchema": map[string]interface{}{
						"type":       "object",
						"properties": map[string]interface{}{"region": map[string]interface{}{"type": "string", "x-mcp-header": region}},
					}},
					map[string]interface{}{"name": "bad", "inputSchema": map[string]interface{}{"type": "object", "x-mcp-header": "Root"}},
				},
				"nextCursor": "p2",
			})
			return
		}
		tools := []interface{}{map[string]interface{}{"name": "page2", "inputSchema": map[string]interface{}{"type": "object"}}}
		if extra != "" {
			tools = append(tools, map[string]interface{}{"name": extra, "inputSchema": map[string]interface{}{"type": "object"}})
		}
		rpcResult(w, req.ID, map[string]interface{}{"tools": tools})
	case "tools/call":
		if r.Header.Get("Mcp-Name") != params.Name {
			s.fail("tools/call: Mcp-Name %q for %q", r.Header.Get("Mcp-Name"), params.Name)
		}
		if params.Name == "lookup" {
			want, _ := params.Arguments["region"].(string)
			if r.Header.Get("Mcp-Param-"+region) != want {
				rpcError(w, http.StatusBadRequest, req.ID, headerMismatchErrorCode, "header mismatch")
				return
			}
		}
		if inputRequired {
			rpcResult(w, req.ID, map[string]interface{}{"resultType": "input_required", "inputRequests": map[string]interface{}{"a": map[string]string{"method": "elicitation/create"}}})
			return
		}
		rpcResult(w, req.ID, map[string]interface{}{"content": []map[string]string{{"type": "text", "text": "ok " + params.Name}}})
	case "subscriptions/listen":
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher := w.(http.Flusher)
		fmt.Fprintf(w, "data: %s\n\n", `{"jsonrpc":"2.0","method":"notifications/subscriptions/acknowledged","params":{"notifications":{"toolsListChanged":true}}}`)
		flusher.Flush()
		s.listenOnce.Do(func() { close(s.listening) })
		for {
			select {
			case <-r.Context().Done():
				return
			case <-s.listChanged:
				fmt.Fprintf(w, "data: %s\n\n", `{"jsonrpc":"2.0","method":"notifications/tools/list_changed"}`)
				flusher.Flush()
			}
		}
	default:
		rpcError(w, http.StatusBadRequest, req.ID, -32601, "method not found")
	}
}

func (s *statelessStub) check(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, b := range s.badRequests {
		t.Error(b)
	}
}

func toolNames(tools []mcp.Tool) string {
	names := make([]string, 0, len(tools))
	for _, tl := range tools {
		names = append(names, tl.Name)
	}
	return strings.Join(names, ",")
}

func TestStateless_FallbackAfterRejectedInitialize(t *testing.T) {
	stub := newStatelessStub(t)
	srv := httptest.NewServer(stub)
	defer srv.Close()
	pool := NewPool(WithNetPolicy(testPolicy))
	defer pool.CloseAll()

	conn, err := pool.GetOrConnect(context.Background(), 1, MCPServerConfig{Transport: TransportHTTP, URL: srv.URL})
	if err != nil {
		t.Fatalf("GetOrConnect: %v", err)
	}
	conn.mu.RLock()
	version, info := conn.protocolVersion, conn.serverInfo
	conn.mu.RUnlock()
	if version != StatelessProtocolVersion || info.Name != "stateless-stub" {
		t.Fatalf("version %q, serverInfo %+v", version, info)
	}
	// Both pages; "bad" (x-mcp-header on the root) is left out.
	tools, _ := pool.GetTools(1)
	if got := toolNames(tools); got != "lookup,page2" {
		t.Fatalf("tools = %s", got)
	}

	res, err := pool.CallTool(context.Background(), 1, "lookup", map[string]interface{}{"region": "eu-west"})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if len(res.Content) != 1 || res.Content[0].Text != "ok lookup" {
		t.Fatalf("result = %+v", res)
	}
	if err := pool.HealthCheck(context.Background(), 1); err != nil {
		t.Fatalf("HealthCheck: %v", err)
	}
	if stub.discoverCalls.Load() < 2 {
		t.Errorf("HealthCheck should use server/discover; calls = %d", stub.discoverCalls.Load())
	}
	stub.check(t)
}

func TestStateless_InitializeAnsweredWithStatelessVersion(t *testing.T) {
	stub := newStatelessStub(t)
	stub.initializeAnswer = "stateless-version"
	srv := httptest.NewServer(stub)
	defer srv.Close()
	pool := NewPool(WithNetPolicy(testPolicy))
	defer pool.CloseAll()

	res, err := pool.Probe(context.Background(), MCPServerConfig{Transport: TransportHTTP, URL: srv.URL})
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if res.ProtocolVersion != StatelessProtocolVersion || res.ServerInfo.Version != "2.0" {
		t.Fatalf("probe = %+v", res)
	}
	stub.check(t)
}

func TestStateless_NoDiscoverWhenInitializeFailsWithoutAnswer(t *testing.T) {
	stub := newStatelessStub(t)
	stub.initializeAnswer = "500"
	srv := httptest.NewServer(stub)
	defer srv.Close()
	pool := NewPool(WithNetPolicy(testPolicy))
	defer pool.CloseAll()

	_, err := pool.Probe(context.Background(), MCPServerConfig{Transport: TransportHTTP, URL: srv.URL})
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("err = %v, want the initialize 500", err)
	}
	if stub.discoverCalls.Load() != 0 {
		t.Fatalf("server/discover sent after a 500")
	}
}

func TestStateless_LegacyServerNeverSeesDiscover(t *testing.T) {
	var discover atomic.Int32
	srv := mockSSEServer(t, func(req mcp.Request) mcp.Response {
		switch req.Method {
		case "initialize":
			return mcp.NewResponse(req.ID, map[string]interface{}{"protocolVersion": MCPProtocolVersion, "serverInfo": map[string]string{"name": "legacy", "version": "1"}})
		case "server/discover":
			discover.Add(1)
		case "tools/list":
			return mcp.NewResponse(req.ID, mcp.ListToolsResult{Tools: []mcp.Tool{{Name: "t"}}})
		}
		return mcp.NewResponse(req.ID, map[string]interface{}{})
	})
	defer srv.Close()
	pool := NewPool(WithNetPolicy(testPolicy))
	defer pool.CloseAll()

	res, err := pool.Probe(context.Background(), MCPServerConfig{Transport: TransportHTTP, URL: srv.URL})
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if res.ProtocolVersion != MCPProtocolVersion || discover.Load() != 0 {
		t.Fatalf("version %q, discover calls %d", res.ProtocolVersion, discover.Load())
	}
}

func TestStateless_HeaderMismatchRelistsAndRetries(t *testing.T) {
	stub := newStatelessStub(t)
	srv := httptest.NewServer(stub)
	defer srv.Close()
	pool := NewPool(WithNetPolicy(testPolicy))
	defer pool.CloseAll()
	if _, err := pool.GetOrConnect(context.Background(), 1, MCPServerConfig{Transport: TransportHTTP, URL: srv.URL}); err != nil {
		t.Fatalf("GetOrConnect: %v", err)
	}
	// The server renames the header after the gateway listed the tools.
	stub.mu.Lock()
	stub.regionHeader = "Zone"
	stub.mu.Unlock()

	res, err := pool.CallTool(context.Background(), 1, "lookup", map[string]interface{}{"region": "us"})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.Content[0].Text != "ok lookup" {
		t.Fatalf("result = %+v", res)
	}
	stub.check(t)
}

func TestStateless_InputRequiredIsRefused(t *testing.T) {
	stub := newStatelessStub(t)
	stub.inputRequired = true
	srv := httptest.NewServer(stub)
	defer srv.Close()
	pool := NewPool(WithNetPolicy(testPolicy))
	defer pool.CloseAll()
	if _, err := pool.GetOrConnect(context.Background(), 1, MCPServerConfig{Transport: TransportHTTP, URL: srv.URL}); err != nil {
		t.Fatalf("GetOrConnect: %v", err)
	}
	_, err := pool.CallTool(context.Background(), 1, "page2", nil)
	if err == nil || !strings.Contains(err.Error(), "asks for input") {
		t.Fatalf("err = %v", err)
	}
}

func TestStateless_ListenRefreshesTools(t *testing.T) {
	stub := newStatelessStub(t)
	srv := httptest.NewServer(stub)
	defer srv.Close()
	changed := make(chan []mcp.Tool, 1)
	pool := NewPool(WithNetPolicy(testPolicy), WithSchemaRefreshCallback(func(_ uint, tools []mcp.Tool) {
		changed <- tools
	}))
	defer pool.CloseAll()
	if _, err := pool.GetOrConnect(context.Background(), 1, MCPServerConfig{Transport: TransportHTTP, URL: srv.URL}); err != nil {
		t.Fatalf("GetOrConnect: %v", err)
	}
	select {
	case <-stub.listening:
	case <-time.After(5 * time.Second):
		t.Fatal("no subscriptions/listen stream opened")
	}

	stub.mu.Lock()
	stub.extraTool = "added"
	stub.mu.Unlock()
	stub.listChanged <- struct{}{}

	select {
	case tools := <-changed:
		if got := toolNames(tools); got != "lookup,page2,added" {
			t.Fatalf("tools after list_changed = %s", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("tool list not refreshed after notifications/tools/list_changed")
	}
	stub.check(t)
}

func TestToolHeaderBindings(t *testing.T) {
	cases := []struct {
		schema  string
		want    string // "path=Header" joined by ","
		wantErr string
	}{
		{`{"type":"object","properties":{"a":{"type":"string","x-mcp-header":"A"}}}`, "a=A", ""},
		{`{"type":"object","properties":{"o":{"type":"object","properties":{"n":{"type":["integer","null"],"x-mcp-header":"N"}}}}}`, "o.n=N", ""},
		{`{"type":"object","x-mcp-header":"R"}`, "", "schema root"},
		{`{"type":"object","properties":{"a":{"type":"object","x-mcp-header":"A"}}}`, "", "string, integer, or boolean"},
		{`{"type":"object","properties":{"a":{"type":"string","x-mcp-header":"A"},"b":{"type":"string","x-mcp-header":"a"}}}`, "", "not unique"},
		{`{"type":"object","properties":{"a":{"type":"string","x-mcp-header":"bad name"}}}`, "", "not a valid header name"},
		{`{"type":"object","properties":{"a":{"anyOf":[{"type":"string","x-mcp-header":"A"}]}}}`, "", "outside of nested properties"},
		{`{"type":"object","properties":{"a":{"type":"string","default":{"x-mcp-header":"A"}}}}`, "", ""},
	}
	for _, c := range cases {
		bindings, err := toolHeaderBindings(json.RawMessage(c.schema))
		if c.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Errorf("%s: err = %v, want %q", c.schema, err, c.wantErr)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", c.schema, err)
			continue
		}
		var got []string
		for _, b := range bindings {
			got = append(got, strings.Join(b.path, ".")+"="+b.header)
		}
		if strings.Join(got, ",") != c.want {
			t.Errorf("%s: bindings = %v, want %s", c.schema, got, c.want)
		}
	}
}

func TestToolParamHeadersAndEncoding(t *testing.T) {
	bindings := []headerBinding{{path: []string{"s"}, header: "S"}, {path: []string{"n"}, header: "N"}, {path: []string{"f"}, header: "F"}, {path: []string{"b"}, header: "B"}, {path: []string{"x"}, header: "X"}}
	h := toolParamHeaders(bindings, map[string]interface{}{"s": " ü ", "n": float64(42), "f": 1.5, "b": true})
	if h["Mcp-Param-S"] != "=?base64?IMO8IA==?=" || h["Mcp-Param-N"] != "42" || h["Mcp-Param-B"] != "true" {
		t.Fatalf("headers = %v", h)
	}
	if _, ok := h["Mcp-Param-F"]; ok {
		t.Errorf("a non-integer number must get no header")
	}
	if _, ok := h["Mcp-Param-X"]; ok {
		t.Errorf("an absent argument must get no header")
	}
	if encodeHeaderValue("plain-value") != "plain-value" || !strings.HasPrefix(encodeHeaderValue("=?base64?x?="), "=?base64?") || encodeHeaderValue("=?base64?x?=") == "=?base64?x?=" {
		t.Errorf("encodeHeaderValue")
	}
}
