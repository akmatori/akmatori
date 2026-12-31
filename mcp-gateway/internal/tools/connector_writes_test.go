package tools

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/akmatori/mcp-gateway/internal/database"
	"github.com/akmatori/mcp-gateway/internal/database/dbtest"
	"github.com/akmatori/mcp-gateway/internal/mcp"
	"github.com/akmatori/mcp-gateway/internal/tools/pagerduty"
)

// These tests call the registered tools of the Grafana, PagerDuty and
// Catchpoint connectors over JSON-RPC, like the agent worker does, with the
// connector in a database and a local server that counts the requests.

type toolArgs = map[string]interface{}

// connectorWriteTools are the tools that change something outside Akmatori.
var connectorWriteTools = map[string]toolArgs{
	"grafana.silence_alert": {
		"matchers":   []interface{}{toolArgs{"name": "alertname", "value": "HighCPU"}},
		"starts_at":  "2026-03-27T00:00:00Z",
		"ends_at":    "2026-03-28T00:00:00Z",
		"created_by": "agent",
		"comment":    "maintenance",
	},
	"grafana.create_annotation":      {"text": "deploy"},
	"pagerduty.acknowledge_incident": {"incident_id": "P1", "requester_email": "a@example.com"},
	"pagerduty.resolve_incident":     {"incident_id": "P1", "requester_email": "a@example.com"},
	"pagerduty.reassign_incident":    {"incident_id": "P1", "requester_email": "a@example.com", "assignee_ids": "U1"},
	"pagerduty.add_incident_note":    {"incident_id": "P1", "requester_email": "a@example.com", "content": "note"},
	"pagerduty.send_event":           {"routing_key": "R1", "event_action": "trigger", "summary": "disk full"},
	"catchpoint.acknowledge_alerts":  {"alert_ids": "1", "action": "acknowledge"},
	"catchpoint.run_instant_test":    {"test_id": "1"},
}

// connectorReadTools are all other tools of the three connectors.
var connectorReadTools = map[string]toolArgs{
	"grafana.search_dashboards":           {},
	"grafana.get_dashboard":               {"uid": "u1"},
	"grafana.get_dashboard_panels":        {"uid": "u1"},
	"grafana.get_alert_rules":             {},
	"grafana.get_alert_instances":         {},
	"grafana.get_alert_rule":              {"uid": "u1"},
	"grafana.list_data_sources":           {},
	"grafana.query_data_source":           {"datasource_uid": "d1", "queries": []interface{}{toolArgs{"refId": "A"}}},
	"grafana.query_prometheus":            {"datasource_uid": "d1", "expr": "up"},
	"grafana.query_loki":                  {"datasource_uid": "d1", "expr": "{app=\"api\"}"},
	"grafana.get_annotations":             {},
	"pagerduty.get_incidents":             {},
	"pagerduty.get_incident":              {"incident_id": "P1"},
	"pagerduty.get_incident_notes":        {"incident_id": "P1"},
	"pagerduty.get_incident_alerts":       {"incident_id": "P1"},
	"pagerduty.get_services":              {},
	"pagerduty.get_on_calls":              {},
	"pagerduty.get_escalation_policies":   {},
	"pagerduty.list_recent_changes":       {},
	"catchpoint.get_alerts":               {},
	"catchpoint.get_alert_details":        {"alert_ids": "1"},
	"catchpoint.get_test_performance":     {"test_ids": "1"},
	"catchpoint.get_test_performance_raw": {"test_ids": "1"},
	"catchpoint.get_tests":                {},
	"catchpoint.get_test_details":         {"test_ids": "1"},
	"catchpoint.get_test_errors":          {},
	"catchpoint.get_internet_outages":     {},
	"catchpoint.get_nodes":                {},
	"catchpoint.get_node_alerts":          {},
}

// twoReads names two reading tools with different paths per connector type: the
// first fills the config cache, the second shows that the cache is still used.
var twoReads = map[string][2]string{
	"grafana":    {"grafana.list_data_sources", "grafana.get_alert_rules"},
	"pagerduty":  {"pagerduty.get_incidents", "pagerduty.get_services"},
	"catchpoint": {"catchpoint.get_tests", "catchpoint.get_nodes"},
}

func writeSetting(tool string) string {
	toolType, _ := mcp.ParseToolName(tool)
	return toolType + "_allow_writes"
}

// connectorSettings leaves the switch out when writes is nil.
func connectorSettings(toolType, url string, writes interface{}) database.JSONB {
	s := database.JSONB{toolType + "_url": url, toolType + "_api_token": "test-token"}
	if writes != nil {
		s[toolType+"_allow_writes"] = writes
	}
	return s
}

// countingServer answers every request with {} and counts it.
func countingServer(t *testing.T) (string, *atomic.Int32) {
	t.Helper()
	requests := &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = io.WriteString(w, "{}")
	}))
	t.Cleanup(srv.Close)
	return srv.URL, requests
}

// connectorGateway registers the tools of the three connectors. send_event goes
// to eventsURL instead of events.pagerduty.com.
func connectorGateway(t *testing.T, eventsURL string) *mcp.Server {
	t.Helper()
	logger := log.New(io.Discard, "", 0)
	server := mcp.NewServer("test", "1.0.0", logger)
	registry := NewRegistry(server, logger)
	registry.registerGrafanaTools()
	registry.registerPagerDutyTools()
	registry.registerCatchpointTools()
	prev := pagerduty.EventsAPIURL
	pagerduty.EventsAPIURL = eventsURL
	t.Cleanup(func() {
		pagerduty.EventsAPIURL = prev
		registry.Stop()
	})
	return server
}

// callTool returns the text of the answer and whether the tool failed.
// instance is the logical name the agent passes, or "".
func callTool(t *testing.T, server *mcp.Server, name, instance string, args toolArgs) (string, bool) {
	t.Helper()
	body, err := json.Marshal(map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params":  mcp.CallToolParams{Name: name, Arguments: args, Instance: instance},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body))
	req.Header.Set("X-Incident-ID", "test-incident")
	rec := httptest.NewRecorder()
	server.HandleHTTP(rec, req)
	var resp struct {
		Result *mcp.CallToolResult `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Result == nil || len(resp.Result.Content) != 1 {
		t.Fatalf("%s: unexpected answer %s (%v)", name, rec.Body.String(), err)
	}
	return resp.Result.Content[0].Text, resp.Result.IsError
}

func mustWork(t *testing.T, server *mcp.Server, name, instance string, args toolArgs) {
	t.Helper()
	if text, failed := callTool(t, server, name, instance, args); failed {
		t.Fatalf("%s failed: %s", name, text)
	}
}

func mustBeRefused(t *testing.T, server *mcp.Server, name, instance string) string {
	t.Helper()
	text, failed := callTool(t, server, name, instance, connectorWriteTools[name])
	if !failed {
		t.Fatalf("%s was not refused: %s", name, text)
	}
	if !strings.Contains(text, writeSetting(name)) || !strings.Contains(text, "nothing was sent") {
		t.Errorf("%s: the error must name %s and say that nothing was sent, got: %s", name, writeSetting(name), text)
	}
	return text
}

func expectRequests(t *testing.T, requests *atomic.Int32, want int32, when string) {
	t.Helper()
	if got := requests.Load(); got != want {
		t.Fatalf("%s: the server got %d requests, want %d", when, got, want)
	}
}

// A new tool of the three connectors must be put into one of the two lists.
func TestConnectorWrites_EveryToolIsListed(t *testing.T) {
	server := connectorGateway(t, "http://unused.invalid")
	if got, want := len(server.Tools()), len(connectorWriteTools)+len(connectorReadTools); got != want {
		t.Errorf("%d tools registered, %d listed in this test", got, want)
	}
	for name := range server.Tools() {
		_, write := connectorWriteTools[name]
		_, read := connectorReadTools[name]
		if write == read {
			t.Errorf("%s must be in exactly one of connectorWriteTools and connectorReadTools", name)
		}
	}
}

func TestConnectorWrites_OnlyWhenTurnedOn(t *testing.T) {
	states := []struct {
		name    string
		writes  interface{}
		allowed bool
	}{
		{"missing", nil, false},
		{"off", false, false},
		{"text instead of a boolean", "true", false},
		{"on", true, true},
	}
	for name, args := range connectorWriteTools {
		toolType, _ := mcp.ParseToolName(name)
		for _, state := range states {
			for _, instance := range []string{"", "prod"} {
				t.Run(name+"/"+state.name+"/instance="+instance, func(t *testing.T) {
					url, requests := countingServer(t)
					server := connectorGateway(t, url)
					dbtest.AddConnector(t, dbtest.Open(t), toolType, "prod", connectorSettings(toolType, url, state.writes))

					if state.allowed {
						mustWork(t, server, name, instance, args)
						expectRequests(t, requests, 1, "switch on")
						return
					}
					text := mustBeRefused(t, server, name, instance)
					expectRequests(t, requests, 0, "switch "+state.name)
					for _, want := range []string{`"PROD"`, "do not retry", "report"} {
						if !strings.Contains(text, want) {
							t.Errorf("the error must contain %s, got: %s", want, text)
						}
					}
				})
			}
		}
	}
}

func TestConnectorWrites_SwitchWorksForTheNextCall(t *testing.T) {
	for name, args := range connectorWriteTools {
		t.Run(name, func(t *testing.T) {
			toolType, _ := mcp.ParseToolName(name)
			url, requests := countingServer(t)
			server := connectorGateway(t, url)
			db := dbtest.Open(t)
			dbtest.AddConnector(t, db, toolType, "prod", connectorSettings(toolType, url, true))

			mustWork(t, server, twoReads[toolType][0], "", nil) // fills the config cache
			mustWork(t, server, name, "", args)
			expectRequests(t, requests, 2, "read and write with the switch on")

			dbtest.SetSettings(t, db, "prod", connectorSettings(toolType, url, false))
			mustBeRefused(t, server, name, "")
			expectRequests(t, requests, 2, "after turning the switch off")

			dbtest.SetSettings(t, db, "prod", connectorSettings(toolType, url, true))
			mustWork(t, server, name, "", args)
			expectRequests(t, requests, 3, "after turning the switch on again")
		})
	}
}

func TestConnectorWrites_RefusedWhenTheSettingCannotBeRead(t *testing.T) {
	for name := range connectorWriteTools {
		for _, failure := range []string{"database closed", "no database", "connector disabled"} {
			t.Run(name+"/"+failure, func(t *testing.T) {
				toolType, _ := mcp.ParseToolName(name)
				url, requests := countingServer(t)
				server := connectorGateway(t, url)
				db := dbtest.Open(t)
				dbtest.AddConnector(t, db, toolType, "prod", connectorSettings(toolType, url, true))
				mustWork(t, server, twoReads[toolType][0], "", nil) // fills the config cache

				switch failure {
				case "database closed":
					sqlDB, err := db.DB()
					if err != nil {
						t.Fatal(err)
					}
					if err := sqlDB.Close(); err != nil {
						t.Fatal(err)
					}
				case "no database":
					database.DB = nil // dbtest restores it
				case "connector disabled":
					if err := db.Model(&database.ToolInstance{}).Where("logical_name = ?", "prod").Update("enabled", false).Error; err != nil {
						t.Fatal(err)
					}
				}

				mustBeRefused(t, server, name, "")
				expectRequests(t, requests, 1, failure)
				// Control: the cached config is still there and still works, so
				// the refusal does not come from a missing config.
				mustWork(t, server, twoReads[toolType][1], "", nil)
				expectRequests(t, requests, 2, "read from the config cache")
			})
		}
	}
}

// With two connectors of a type, the switch of one must not open the other, and
// a write goes to the connector whose switch was read.
func TestConnectorWrites_TwoConnectors(t *testing.T) {
	for name, args := range connectorWriteTools {
		if name == "pagerduty.send_event" {
			continue // goes to the address of the Events API, not of the connector
		}
		t.Run(name, func(t *testing.T) {
			toolType, _ := mcp.ParseToolName(name)
			urlA, requestsA := countingServer(t)
			urlB, requestsB := countingServer(t)
			server := connectorGateway(t, "http://unused.invalid")
			db := dbtest.Open(t)
			dbtest.AddConnector(t, db, toolType, "a", connectorSettings(toolType, urlA, true))
			dbtest.AddConnector(t, db, toolType, "b", connectorSettings(toolType, urlB, false))

			if text := mustBeRefused(t, server, name, "b"); !strings.Contains(text, `"B"`) {
				t.Errorf("the error must name connector B, got: %s", text)
			}
			mustWork(t, server, name, "a", args)
			mustWork(t, server, twoReads[toolType][0], "", nil) // caches a as the default
			expectRequests(t, requestsA, 2, "connector a")

			// b becomes the default while the cache still holds a.
			if err := db.Model(&database.ToolInstance{}).Where("logical_name = ?", "a").Update("enabled", false).Error; err != nil {
				t.Fatal(err)
			}
			mustBeRefused(t, server, name, "")
			expectRequests(t, requestsB, 0, "connector b with the switch off")
			dbtest.SetSettings(t, db, "b", connectorSettings(toolType, urlB, true))
			mustWork(t, server, name, "", args)
			expectRequests(t, requestsB, 1, "connector b with the switch on")
			expectRequests(t, requestsA, 2, "connector a after it was disabled")
		})
	}
}

func TestConnectorReads_WorkWithTheSwitchOff(t *testing.T) {
	for name, args := range connectorReadTools {
		toolType, _ := mcp.ParseToolName(name)
		for state, writes := range map[string]interface{}{"missing": nil, "off": false} {
			t.Run(name+"/"+state, func(t *testing.T) {
				url, requests := countingServer(t)
				server := connectorGateway(t, url)
				dbtest.AddConnector(t, dbtest.Open(t), toolType, "prod", connectorSettings(toolType, url, writes))
				mustWork(t, server, name, "", args)
				expectRequests(t, requests, 1, "switch "+state)
			})
		}
	}
}

// The settings form shows the description as the label and the warning next to it.
func TestConnectorWrites_SchemaAndDescriptions(t *testing.T) {
	server := connectorGateway(t, "http://unused.invalid")
	for name := range connectorWriteTools {
		toolType, action := mcp.ParseToolName(name)
		setting := writeSetting(name)
		schema, _ := GetToolSchema(toolType)

		prop, ok := schema.SettingsSchema.Properties[setting]
		if !ok {
			t.Errorf("%s: setting %s is missing in the schema", name, setting)
			continue
		}
		if prop.Type != "boolean" || prop.Default != false || prop.Advanced || prop.Warning == "" {
			t.Errorf("%s must be a visible boolean, off by default and with a warning: %+v", setting, prop)
		}
		if !strings.HasPrefix(prop.Description, "Allow write operations") || !strings.Contains(prop.Description, action) {
			t.Errorf("%s: the label must start with \"Allow write operations\" and name %s: %q", setting, action, prop.Description)
		}

		if desc := server.Tools()[name].Description; !strings.Contains(desc, setting) {
			t.Errorf("%s: the tool description must name %s: %q", name, setting, desc)
		}
		found := false
		for _, fn := range schema.Functions {
			if fn.Name == action {
				found = strings.Contains(fn.Description, setting)
			}
		}
		if !found {
			t.Errorf("%s: the function description in the schema must name %s", name, setting)
		}
	}
}
