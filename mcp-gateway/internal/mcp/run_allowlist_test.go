package mcp

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/akmatori/mcp-gateway/internal/auth"
)

// fakeRunAllowlists serves fixed allowlists per (run, scope), failing closed
// like auth.RunAllowlists.
type fakeRunAllowlists struct {
	runs map[string]struct {
		scope   string
		entries []auth.AllowlistEntry
	}
}

func (f *fakeRunAllowlists) RunAllowlist(_ context.Context, runID, scopeID string) []auth.AllowlistEntry {
	r, ok := f.runs[runID]
	if !ok || runID == "" || scopeID == "" || r.scope != scopeID {
		return []auth.AllowlistEntry{}
	}
	return r.entries
}

func newRunAuthServer(t *testing.T) *Server {
	t.Helper()
	s := newTestServer()
	authorizer := auth.NewAuthorizer(0)
	t.Cleanup(authorizer.Stop)
	s.SetAuthorizer(authorizer)
	s.SetRunAllowlists(&fakeRunAllowlists{runs: map[string]struct {
		scope   string
		entries []auth.AllowlistEntry
	}{
		"run-1": {scope: "inc-1", entries: []auth.AllowlistEntry{{InstanceID: 1, LogicalName: "prod-ssh", ToolType: "ssh"}}},
	}})
	for _, name := range []string{"ssh.execute_command", "zabbix.get_hosts"} {
		s.RegisterTool(Tool{Name: name, Description: name, InputSchema: InputSchema{Type: "object"}}, echoHandler)
	}
	return s
}

func wideHeaderAllowlist(t *testing.T) string {
	t.Helper()
	b, err := json.Marshal([]auth.AllowlistEntry{
		{InstanceID: 1, LogicalName: "prod-ssh", ToolType: "ssh"},
		{InstanceID: 2, LogicalName: "prod-zabbix", ToolType: "zabbix"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRunAllowlist_RunToolAllowed(t *testing.T) {
	s := newRunAuthServer(t)
	resp := sendJSONRPCWithHeaders(t, s, "tools/call",
		CallToolParams{Name: "ssh.execute_command", Arguments: map[string]interface{}{"command": "uptime"}},
		map[string]string{"X-Incident-ID": "inc-1", RunIDHeader: "run-1"})
	if resp.Error != nil {
		t.Fatalf("expected the run's tool to pass, got %s", resp.Error.Message)
	}
}

func TestRunAllowlist_HeaderCannotWidenTheRun(t *testing.T) {
	s := newRunAuthServer(t)
	resp := sendJSONRPCWithHeaders(t, s, "tools/call",
		CallToolParams{Name: "zabbix.get_hosts", Arguments: map[string]interface{}{}},
		map[string]string{"X-Incident-ID": "inc-1", RunIDHeader: "run-1", "X-Tool-Allowlist": wideHeaderAllowlist(t)})
	if resp.Error == nil || resp.Error.Code != InvalidRequest {
		t.Fatalf("expected the header to be ignored and zabbix refused, got %+v", resp)
	}
}

func TestRunAllowlist_RejectsCallsWithoutAValidRun(t *testing.T) {
	cases := []struct {
		name    string
		headers map[string]string
	}{
		{"no run id", map[string]string{"X-Incident-ID": "inc-1"}},
		{"no incident id", map[string]string{RunIDHeader: "run-1"}},
		{"no headers", map[string]string{}},
		{"unknown run", map[string]string{"X-Incident-ID": "inc-1", RunIDHeader: "run-x"}},
		{"run of another scope", map[string]string{"X-Incident-ID": "inc-2", RunIDHeader: "run-1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newRunAuthServer(t)
			headers := map[string]string{"X-Tool-Allowlist": wideHeaderAllowlist(t)}
			for k, v := range tc.headers {
				headers[k] = v
			}
			resp := sendJSONRPCWithHeaders(t, s, "tools/call",
				CallToolParams{Name: "ssh.execute_command", Arguments: map[string]interface{}{"command": "uptime"}},
				headers)
			if resp.Error == nil || resp.Error.Code != InvalidRequest {
				t.Fatalf("expected the call to be refused, got %+v", resp)
			}
		})
	}
}

func TestRunAllowlist_ListToolsWithoutRunIsEmpty(t *testing.T) {
	s := newRunAuthServer(t)
	resp := sendJSONRPCWithHeaders(t, s, "tools/list", nil,
		map[string]string{"X-Incident-ID": "inc-1", "X-Tool-Allowlist": wideHeaderAllowlist(t)})
	if resp.Error != nil {
		t.Fatalf("tools/list: %s", resp.Error.Message)
	}
	b, _ := json.Marshal(resp.Result)
	var result ListToolsResult
	if err := json.Unmarshal(b, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Tools) != 0 {
		t.Fatalf("expected no tools without a run, got %d", len(result.Tools))
	}

	resp = sendJSONRPCWithHeaders(t, s, "tools/list", nil,
		map[string]string{"X-Incident-ID": "inc-1", RunIDHeader: "run-1"})
	b, _ = json.Marshal(resp.Result)
	result = ListToolsResult{}
	if err := json.Unmarshal(b, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Tools) != 1 || result.Tools[0].Name != "ssh.execute_command" {
		t.Fatalf("expected only the run's ssh tool, got %+v", result.Tools)
	}
}

// The detail of a tool outside the run's allowlist answers like an unknown
// tool: no description and no schema.
func TestRunAllowlist_ToolDetailNeedsTheToolType(t *testing.T) {
	s := newRunAuthServer(t)
	detail := func(toolType string, headers map[string]string) Response {
		name := toolType + ".some_tool"
		s.SetDiscoverer(&mockDiscoverer{detail: &GetToolDetailResult{Name: name, ToolType: toolType, InputSchema: InputSchema{Type: "object"}}})
		return sendJSONRPCWithHeaders(t, s, "tools/detail", GetToolDetailParams{ToolName: name}, headers)
	}
	run := map[string]string{"X-Incident-ID": "inc-1", RunIDHeader: "run-1"}

	if resp := detail("ssh", run); resp.Error != nil {
		t.Fatalf("detail of the run's tool: %s", resp.Error.Message)
	}
	if resp := detail("zabbix", run); resp.Error == nil || resp.Error.Code != MethodNotFound || resp.Result != nil {
		t.Fatalf("detail of another tool: got %+v, want not found", resp)
	}
	if resp := detail("ssh", map[string]string{"X-Incident-ID": "inc-1"}); resp.Error == nil || resp.Result != nil {
		t.Fatalf("detail without a run: got %+v, want not found", resp)
	}
}
