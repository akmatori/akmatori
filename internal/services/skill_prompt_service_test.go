package services

import (
	"strings"
	"testing"

	"github.com/akmatori/akmatori/internal/database"
)

func sshToolInstance(settings database.JSONB) database.ToolInstance {
	return database.ToolInstance{
		ID:          1,
		Name:        "prod-ssh",
		LogicalName: "prod-ssh",
		Enabled:     true,
		Settings:    settings,
		ToolType: database.ToolType{
			ID:   1,
			Name: "ssh",
		},
	}
}

// --- extractToolDetails tests ---

func TestExtractToolDetails_SSHWithConfiguredHosts(t *testing.T) {
	tool := sshToolInstance(database.JSONB{
		"ssh_hosts": []interface{}{
			map[string]interface{}{"hostname": "web-1", "address": "10.0.0.1"},
			map[string]interface{}{"hostname": "db-1", "address": "10.0.0.2"},
		},
	})

	details := extractToolDetails(tool)

	if !strings.Contains(details, "web-1") || !strings.Contains(details, "db-1") {
		t.Errorf("expected configured hostnames in details, got: %s", details)
	}
	if !strings.Contains(details, "Configured hosts:") {
		t.Error("expected 'Configured hosts:' label")
	}
}

func TestExtractToolDetails_SSHAdhocEnabled(t *testing.T) {
	tool := sshToolInstance(database.JSONB{
		"allow_adhoc_connections": true,
		"adhoc_default_user":      "deploy",
		"adhoc_default_port":      float64(2222),
	})

	details := extractToolDetails(tool)

	if !strings.Contains(details, "Ad-hoc connections enabled") {
		t.Errorf("expected ad-hoc note, got: %s", details)
	}
	if !strings.Contains(details, "deploy") {
		t.Errorf("expected default user 'deploy' in details, got: %s", details)
	}
	if !strings.Contains(details, "2222") {
		t.Errorf("expected port 2222 in details, got: %s", details)
	}
	if !strings.Contains(details, "read-only") {
		t.Errorf("expected read-only note for ad-hoc, got: %s", details)
	}
}

func TestExtractToolDetails_SSHAdhocWriteEnabled(t *testing.T) {
	tool := sshToolInstance(database.JSONB{
		"allow_adhoc_connections":    true,
		"adhoc_allow_write_commands": true,
	})

	details := extractToolDetails(tool)

	if !strings.Contains(details, "Ad-hoc connections enabled") {
		t.Errorf("expected ad-hoc note, got: %s", details)
	}
	if strings.Contains(details, "read-only") {
		t.Errorf("expected no read-only note when write is allowed, got: %s", details)
	}
	if !strings.Contains(details, "allowed") {
		t.Errorf("expected 'allowed' note for write commands, got: %s", details)
	}
}

func TestExtractToolDetails_SSHAdhocDisabled(t *testing.T) {
	tool := sshToolInstance(database.JSONB{
		"allow_adhoc_connections": false,
		"ssh_hosts": []interface{}{
			map[string]interface{}{"hostname": "web-1", "address": "10.0.0.1"},
		},
	})

	details := extractToolDetails(tool)

	if strings.Contains(details, "Ad-hoc") {
		t.Errorf("expected no ad-hoc note when disabled, got: %s", details)
	}
	if !strings.Contains(details, "web-1") {
		t.Errorf("expected configured host listed, got: %s", details)
	}
}

func TestExtractToolDetails_SSHAdhocDefaultUserFallback(t *testing.T) {
	tool := sshToolInstance(database.JSONB{
		"allow_adhoc_connections": true,
		// no adhoc_default_user set — should default to "root"
	})

	details := extractToolDetails(tool)

	if !strings.Contains(details, "root") {
		t.Errorf("expected default user 'root' when not specified, got: %s", details)
	}
}

func TestExtractToolDetails_NilSettings(t *testing.T) {
	tool := sshToolInstance(nil)
	details := extractToolDetails(tool)
	if details != "" {
		t.Errorf("expected empty details for nil settings, got: %s", details)
	}
}

func TestExtractToolDetails_NonSSHTool(t *testing.T) {
	tool := database.ToolInstance{
		ID:       2,
		Name:     "prod-zabbix",
		Settings: database.JSONB{"url": "https://zabbix.example.com"},
		ToolType: database.ToolType{ID: 2, Name: "zabbix"},
	}
	details := extractToolDetails(tool)
	if details != "" {
		t.Errorf("expected empty details for non-SSH tool, got: %s", details)
	}
}

// --- generateToolUsageExample tests ---

func TestGenerateToolUsageExample_SSHBasic(t *testing.T) {
	tool := sshToolInstance(database.JSONB{
		"ssh_hosts": []interface{}{
			map[string]interface{}{
				"hostname":             "web-1",
				"address":              "10.0.0.1",
				"allow_write_commands": false,
			},
		},
	})

	example := generateToolUsageExample(tool)

	if !strings.Contains(example, "gateway_call") {
		t.Error("expected gateway_call in example")
	}
	if !strings.Contains(example, `"ssh.execute_command"`) {
		t.Error("expected ssh.execute_command tool name in example")
	}
	if !strings.Contains(example, `"prod-ssh"`) {
		t.Errorf("expected logical name prod-ssh in example, got: %s", example)
	}
	if !strings.Contains(example, "Read-only mode") {
		t.Error("expected read-only note for read-only host")
	}
	// Verify inline parameter schemas are present
	if !strings.Contains(example, "**Parameters:**") {
		t.Error("expected **Parameters:** section in SSH example")
	}
	if !strings.Contains(example, "command*") {
		t.Errorf("expected command* required param marker, got: %s", example)
	}
}

func TestGenerateToolUsageExample_SSHAdhocEnabled(t *testing.T) {
	tool := sshToolInstance(database.JSONB{
		"allow_adhoc_connections": true,
		"ssh_hosts": []interface{}{
			map[string]interface{}{
				"hostname":             "web-1",
				"address":              "10.0.0.1",
				"allow_write_commands": true,
			},
		},
	})

	example := generateToolUsageExample(tool)

	if !strings.Contains(example, "Ad-hoc") {
		t.Errorf("expected ad-hoc example when enabled, got: %s", example)
	}
	if !strings.Contains(example, "<hostname-or-ip>") {
		t.Errorf("expected ad-hoc server placeholder, got: %s", example)
	}
	if !strings.Contains(example, `"ssh.get_server_info"`) {
		t.Errorf("expected ad-hoc get_server_info example, got: %s", example)
	}
}

func TestGenerateToolUsageExample_SSHAdhocDisabled(t *testing.T) {
	tool := sshToolInstance(database.JSONB{
		"allow_adhoc_connections": false,
		"ssh_hosts": []interface{}{
			map[string]interface{}{
				"hostname":             "web-1",
				"address":              "10.0.0.1",
				"allow_write_commands": true,
			},
		},
	})

	example := generateToolUsageExample(tool)

	if strings.Contains(example, "Ad-hoc") {
		t.Errorf("expected no ad-hoc example when disabled, got: %s", example)
	}
}

func TestGenerateToolUsageExample_Zabbix(t *testing.T) {
	tool := database.ToolInstance{
		ID:          3,
		Name:        "prod-zabbix",
		LogicalName: "prod-zabbix",
		Settings:    database.JSONB{},
		ToolType:    database.ToolType{ID: 2, Name: "zabbix"},
	}

	example := generateToolUsageExample(tool)

	if !strings.Contains(example, "gateway_call") {
		t.Error("expected gateway_call in example")
	}
	if !strings.Contains(example, `"prod-zabbix"`) {
		t.Errorf("expected logical name prod-zabbix, got: %s", example)
	}
	// Verify all tool methods have usage examples
	for _, fn := range []string{"zabbix.get_hosts", "zabbix.get_problems", "zabbix.get_history", "zabbix.get_items\"", "zabbix.get_items_batch", "zabbix.get_triggers", "zabbix.api_request"} {
		if !strings.Contains(example, fn) {
			t.Errorf("expected example for %s, got: %s", fn, example)
		}
	}
	// Verify inline parameter schemas are present
	if !strings.Contains(example, "**Parameters:**") {
		t.Error("expected **Parameters:** section in zabbix example")
	}
	if !strings.Contains(example, "searches*") {
		t.Errorf("expected searches* required param marker for get_items_batch, got: %s", example)
	}
	if !strings.Contains(example, "method*") {
		t.Errorf("expected method* required param marker for api_request, got: %s", example)
	}
}

func TestGenerateToolUsageExample_SSHAdhocWriteNoReadOnlyNote(t *testing.T) {
	// When ad-hoc connections and write are both enabled (no configured hosts),
	// the read-only note should NOT appear
	tool := sshToolInstance(database.JSONB{
		"allow_adhoc_connections":    true,
		"adhoc_allow_write_commands": true,
	})

	example := generateToolUsageExample(tool)

	if strings.Contains(example, "Read-only mode") {
		t.Errorf("expected no read-only note when ad-hoc write is enabled, got: %s", example)
	}
}

func TestGenerateToolUsageExample_SSHAdhocOnlyNoHostlessExamples(t *testing.T) {
	// When ad-hoc is enabled but no configured hosts exist,
	// hostless calls should NOT appear
	tool := sshToolInstance(database.JSONB{
		"allow_adhoc_connections":    true,
		"adhoc_allow_write_commands": false,
	})

	example := generateToolUsageExample(tool)

	// Should have ad-hoc examples with servers param
	if !strings.Contains(example, "Ad-hoc") {
		t.Errorf("expected ad-hoc example, got: %s", example)
	}
	if !strings.Contains(example, `"<hostname-or-ip>"`) {
		t.Errorf("expected ad-hoc servers placeholder, got: %s", example)
	}
	// Should NOT have hostless calls that would error (configured host examples without servers)
	if strings.Contains(example, `"ssh.test_connectivity", {}`) {
		t.Errorf("ad-hoc-only config should not show hostless test_connectivity, got: %s", example)
	}
	if strings.Contains(example, `"ssh.get_server_info", {}`) {
		t.Errorf("ad-hoc-only config should not show hostless get_server_info, got: %s", example)
	}
}

func TestGenerateToolUsageExample_SSHMixedPermissions_ConfigWriteAdhocReadOnly(t *testing.T) {
	// Configured hosts allow writes, ad-hoc is read-only
	// Should show read-only warning for ad-hoc
	tool := sshToolInstance(database.JSONB{
		"allow_adhoc_connections":    true,
		"adhoc_allow_write_commands": false,
		"ssh_hosts": []interface{}{
			map[string]interface{}{
				"hostname":             "web-1",
				"address":              "10.0.0.1",
				"allow_write_commands": true,
			},
		},
	})

	example := generateToolUsageExample(tool)

	if !strings.Contains(example, "ad-hoc") {
		t.Errorf("expected ad-hoc read-only warning, got: %s", example)
	}
}

func TestGenerateToolUsageExample_SSHMixedPermissions_ConfigReadOnlyAdhocWrite(t *testing.T) {
	// Configured hosts are read-only, ad-hoc allows writes
	// Should show read-only warning for configured hosts
	tool := sshToolInstance(database.JSONB{
		"allow_adhoc_connections":    true,
		"adhoc_allow_write_commands": true,
		"ssh_hosts": []interface{}{
			map[string]interface{}{
				"hostname":             "web-1",
				"address":              "10.0.0.1",
				"allow_write_commands": false,
			},
		},
	})

	example := generateToolUsageExample(tool)

	if !strings.Contains(example, "configured hosts") {
		t.Errorf("expected configured hosts read-only warning, got: %s", example)
	}
	if !strings.Contains(example, "Ad-hoc connections allow write") {
		t.Errorf("expected ad-hoc write note, got: %s", example)
	}
}

func TestGenerateToolUsageExample_SSHNoHostsNoAdhoc(t *testing.T) {
	// Neither configured hosts nor ad-hoc — tool is misconfigured
	tool := sshToolInstance(database.JSONB{
		"allow_adhoc_connections": false,
	})

	example := generateToolUsageExample(tool)

	if !strings.Contains(example, "not configured") {
		t.Errorf("expected misconfiguration message, got: %s", example)
	}
	if strings.Contains(example, "gateway_call") {
		t.Errorf("misconfigured tool should not show gateway_call examples, got: %s", example)
	}
}

func TestGenerateToolUsageExample_SSHEmptyHostsNoAdhoc(t *testing.T) {
	// Empty hosts array and no ad-hoc — tool is misconfigured
	tool := sshToolInstance(database.JSONB{
		"ssh_hosts": []interface{}{},
	})

	example := generateToolUsageExample(tool)

	if !strings.Contains(example, "not configured") {
		t.Errorf("expected misconfiguration message, got: %s", example)
	}
}

func TestGenerateToolUsageExample_SSHBlankHostsNoAdhoc(t *testing.T) {
	// Blank host entries (empty address) and no ad-hoc — tool is misconfigured
	tool := sshToolInstance(database.JSONB{
		"ssh_hosts": []interface{}{
			map[string]interface{}{"hostname": "", "address": ""},
			map[string]interface{}{"hostname": " ", "address": "  "},
		},
	})

	example := generateToolUsageExample(tool)

	if !strings.Contains(example, "not configured") {
		t.Errorf("expected misconfiguration message for blank hosts, got: %s", example)
	}
}

func TestSSHAllHostsAllowWrite_SkipsBlankAddresses(t *testing.T) {
	// A blank-address row with allow_write_commands=false should not
	// cause sshAllHostsAllowWrite to return false when all real hosts allow writes.
	tool := sshToolInstance(database.JSONB{
		"ssh_hosts": []interface{}{
			map[string]interface{}{"hostname": "web-1", "address": "10.0.0.1", "allow_write_commands": true},
			map[string]interface{}{"hostname": "", "address": "", "allow_write_commands": false}, // blank placeholder
			map[string]interface{}{"hostname": "db-1", "address": "10.0.0.2", "allow_write_commands": true},
		},
	})

	if !sshAllHostsAllowWrite(tool) {
		t.Error("expected sshAllHostsAllowWrite=true (blank rows should be skipped)")
	}
}

func TestSSHAllHostsAllowWrite_AllBlankReturnsFalse(t *testing.T) {
	tool := sshToolInstance(database.JSONB{
		"ssh_hosts": []interface{}{
			map[string]interface{}{"hostname": "", "address": "", "allow_write_commands": true},
		},
	})

	if sshAllHostsAllowWrite(tool) {
		t.Error("expected sshAllHostsAllowWrite=false when all hosts have blank addresses")
	}
}

func TestExtractToolDetails_SkipsBlankAddressHosts(t *testing.T) {
	// A host row with a hostname but blank address should not appear in configured hosts
	tool := sshToolInstance(database.JSONB{
		"ssh_hosts": []interface{}{
			map[string]interface{}{"hostname": "real-server", "address": "10.0.0.1"},
			map[string]interface{}{"hostname": "bogus-entry", "address": ""},
		},
	})

	details := extractToolDetails(tool)

	if !strings.Contains(details, "real-server") {
		t.Errorf("expected real-server in details, got: %s", details)
	}
	if strings.Contains(details, "bogus-entry") {
		t.Errorf("bogus-entry with blank address should be filtered out, got: %s", details)
	}
}

func TestGenerateToolUsageExample_VictoriaMetrics(t *testing.T) {
	tool := database.ToolInstance{
		ID:          4,
		Name:        "prod-vm",
		LogicalName: "prod-vm",
		Settings:    database.JSONB{},
		ToolType:    database.ToolType{ID: 3, Name: "victoria_metrics"},
	}

	example := generateToolUsageExample(tool)

	if !strings.Contains(example, "gateway_call") {
		t.Error("expected gateway_call in example")
	}
	if !strings.Contains(example, `"prod-vm"`) {
		t.Errorf("expected logical name prod-vm, got: %s", example)
	}
	// Verify all tool methods have usage examples
	for _, fn := range []string{"victoria_metrics.instant_query", "victoria_metrics.range_query", "victoria_metrics.label_values", "victoria_metrics.series", "victoria_metrics.api_request"} {
		if !strings.Contains(example, fn) {
			t.Errorf("expected example for %s, got: %s", fn, example)
		}
	}
	// Verify inline parameter schemas are present
	if !strings.Contains(example, "**Parameters:**") {
		t.Error("expected **Parameters:** section in victoria_metrics example")
	}
	for _, param := range []string{"instant_query", "range_query", "label_values", "series", "api_request"} {
		if !strings.Contains(example, "`"+param+"`") {
			t.Errorf("expected parameter reference for %s, got: %s", param, example)
		}
	}
	if !strings.Contains(example, "label_name*") {
		t.Errorf("expected label_name* required param marker, got: %s", example)
	}
}

func TestGenerateToolUsageExample_VictoriaMetricsContainsPromQL(t *testing.T) {
	tool := database.ToolInstance{
		ID:          7,
		Name:        "staging-vm",
		LogicalName: "staging-vm",
		Settings:    database.JSONB{},
		ToolType:    database.ToolType{ID: 3, Name: "victoria_metrics"},
	}

	example := generateToolUsageExample(tool)

	// Verify examples contain realistic PromQL patterns
	if !strings.Contains(example, "rate(http_requests_total[5m])") {
		t.Errorf("expected PromQL example in range_query, got: %s", example)
	}
	if !strings.Contains(example, `"__name__"`) {
		t.Errorf("expected __name__ label in label_values example, got: %s", example)
	}
}

func TestExtractToolDetails_VictoriaMetricsTool(t *testing.T) {
	tool := database.ToolInstance{
		ID:       4,
		Name:     "prod-vm",
		Settings: database.JSONB{"vm_url": "https://vm.example.com"},
		ToolType: database.ToolType{ID: 3, Name: "victoria_metrics"},
	}
	details := extractToolDetails(tool)
	if details != "" {
		t.Errorf("expected empty details for victoria_metrics tool (no agent-relevant config), got: %s", details)
	}
}

// TestGenerateToolUsageExample_NewToolTypes asserts that grafana, catchpoint,
// pagerduty, clickhouse, netbox, and kubernetes render full parameter schemas
// and gateway_call examples in the Assigned Tools section instead of falling
// through to the one-line default branch.
func TestGenerateToolUsageExample_NewToolTypes(t *testing.T) {
	cases := []struct {
		toolType       string
		logicalName    string
		settings       database.JSONB
		expectMethods  []string
		expectRequired []string
		expectFooter   string
		expectLiteral  []string
	}{
		{
			toolType:    "grafana",
			logicalName: "prod-grafana",
			expectMethods: []string{
				"grafana.search_dashboards",
				"grafana.get_dashboard",
				"grafana.get_dashboard_panels",
				"grafana.list_data_sources",
				"grafana.query_prometheus",
				"grafana.query_loki",
				"grafana.get_alert_rules",
				"grafana.get_alert_instances",
			},
			expectRequired: []string{"uid*", "datasource_uid*", "expr*"},
			expectLiteral: []string{
				"`silence_alert` **(write)**",
				"`create_annotation` **(write)**",
				"**(write)** marks methods that mutate state",
			},
		},
		{
			toolType:    "catchpoint",
			logicalName: "prod-catchpoint",
			settings:    database.JSONB{"catchpoint_allow_writes": true},
			expectMethods: []string{
				"catchpoint.get_alerts",
				"catchpoint.get_alert_details",
				"catchpoint.get_tests",
				"catchpoint.get_test_performance",
				"catchpoint.get_test_errors",
				"catchpoint.get_internet_outages",
				"catchpoint.get_nodes",
				"catchpoint.acknowledge_alerts",
			},
			expectRequired: []string{"alert_ids*", "action*", "test_ids*"},
			expectLiteral: []string{
				"`acknowledge_alerts` **(write)**",
				"`run_instant_test` **(write)**",
				"`assignee` is required when `action=\"assign\"`",
			},
		},
		{
			toolType:    "pagerduty",
			logicalName: "prod-pagerduty",
			settings:    database.JSONB{"pagerduty_allow_writes": true},
			expectMethods: []string{
				"pagerduty.get_incidents",
				"pagerduty.get_incident",
				"pagerduty.get_incident_notes",
				"pagerduty.get_services",
				"pagerduty.get_on_calls",
				"pagerduty.acknowledge_incident",
				"pagerduty.add_incident_note",
				"pagerduty.send_event",
			},
			expectRequired: []string{"incident_id*", "requester_email*", "routing_key*", "event_action*"},
			expectLiteral: []string{
				`"summary": "Disk usage > 90%"`,
				"`acknowledge_incident` **(write)**",
				"`resolve_incident` **(write)**",
				"`reassign_incident` **(write)**",
				"`add_incident_note` **(write)**",
				"`send_event` **(write)**",
				"`summary` is required when `event_action=\"trigger\"`",
				"`dedup_key` is required when `event_action=\"acknowledge\"`",
			},
		},
		{
			toolType:    "clickhouse",
			logicalName: "prod-clickhouse",
			expectMethods: []string{
				"clickhouse.execute_query",
				"clickhouse.show_databases",
				"clickhouse.describe_table",
				"clickhouse.get_query_log",
				"clickhouse.get_running_queries",
				"clickhouse.get_merges",
				"clickhouse.get_parts_info",
				"clickhouse.get_cluster_info",
			},
			expectRequired: []string{"query*", "table_name*"},
			expectFooter:   "All queries are read-only",
		},
		{
			toolType:    "netbox",
			logicalName: "prod-netbox",
			expectMethods: []string{
				"netbox.get_devices",
				"netbox.get_device",
				"netbox.get_interfaces",
				"netbox.get_ip_addresses",
				"netbox.get_prefixes",
				"netbox.get_virtual_machines",
				"netbox.get_circuits",
				"netbox.api_request",
			},
			expectRequired: []string{"id*", "path*"},
			expectFooter:   "All endpoints are read-only.",
		},
		{
			toolType:    "kubernetes",
			logicalName: "prod-k8s",
			expectMethods: []string{
				"kubernetes.get_namespaces",
				"kubernetes.get_pods",
				"kubernetes.get_pod_detail",
				"kubernetes.get_pod_logs",
				"kubernetes.get_events",
				"kubernetes.get_deployments",
				"kubernetes.get_nodes",
				"kubernetes.get_node_detail",
			},
			expectRequired: []string{"namespace*", "name*", "path*"},
			expectFooter:   "All endpoints are read-only GET requests.",
			expectLiteral: []string{
				"`container` is required for multi-container pods",
			},
		},
		{
			toolType:    "incidents",
			logicalName: "incidents",
			expectMethods: []string{
				"incidents.list",
				"incidents.get",
			},
			expectRequired: []string{"uuid*"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.toolType, func(t *testing.T) {
			tool := database.ToolInstance{
				ID:          10,
				Name:        tc.logicalName,
				LogicalName: tc.logicalName,
				Settings:    tc.settings,
				ToolType:    database.ToolType{ID: 10, Name: tc.toolType},
			}

			example := generateToolUsageExample(tool)

			if got := strings.Count(example, "**Parameters:**"); got != 1 {
				t.Errorf("expected exactly one **Parameters:** section for %s, got %d: %s", tc.toolType, got, example)
			}
			if !strings.Contains(example, "(* = required)") {
				t.Errorf("expected '(* = required)' footer for %s, got: %s", tc.toolType, example)
			}
			if got := strings.Count(example, "Usage (via gateway_call):"); got != 1 {
				t.Errorf("expected exactly one 'Usage (via gateway_call):' heading for %s, got %d: %s", tc.toolType, got, example)
			}
			if !strings.Contains(example, `"`+tc.logicalName+`"`) {
				t.Errorf("expected logical name %q in example for %s, got: %s", tc.logicalName, tc.toolType, example)
			}
			// Detect fmt.Sprintf placeholder/argument count mismatches in any new case.
			if strings.Contains(example, "%!") {
				t.Errorf("rendered example for %s contains a fmt formatting error marker (%%!...): %s", tc.toolType, example)
			}
			for _, m := range tc.expectMethods {
				if !strings.Contains(example, m) {
					t.Errorf("expected method %s in %s example, got: %s", m, tc.toolType, example)
				}
			}
			for _, req := range tc.expectRequired {
				if !strings.Contains(example, req) {
					t.Errorf("expected required-param marker %s in %s example, got: %s", req, tc.toolType, example)
				}
			}
			if tc.expectFooter != "" && !strings.Contains(example, tc.expectFooter) {
				t.Errorf("expected footer note %q in %s example, got: %s", tc.expectFooter, tc.toolType, example)
			}
			for _, lit := range tc.expectLiteral {
				if !strings.Contains(example, lit) {
					t.Errorf("expected literal %q in %s example, got: %s", lit, tc.toolType, example)
				}
			}
		})
	}
}

func TestGenerateToolUsageExample_UnknownToolType(t *testing.T) {
	tool := database.ToolInstance{
		ID:          5,
		Name:        "custom-tool",
		LogicalName: "custom-tool",
		Settings:    database.JSONB{},
		ToolType:    database.ToolType{ID: 3, Name: "custom"},
	}

	example := generateToolUsageExample(tool)

	if !strings.Contains(example, "gateway_call") {
		t.Errorf("expected gateway_call in example, got: %s", example)
	}
	if !strings.Contains(example, `"custom-tool"`) {
		t.Errorf("expected logical name in example, got: %s", example)
	}
}

func TestGenerateToolUsageExample_FallbackToNameWhenNoLogicalName(t *testing.T) {
	tool := database.ToolInstance{
		ID:          6,
		Name:        "my-tool",
		LogicalName: "", // no logical name set
		Settings:    database.JSONB{},
		ToolType:    database.ToolType{ID: 4, Name: "custom"},
	}

	example := generateToolUsageExample(tool)

	if !strings.Contains(example, `"my-tool"`) {
		t.Errorf("expected fallback to Name when LogicalName is empty, got: %s", example)
	}
}

func TestGenerateToolUsageExample_SSHUsesLogicalName(t *testing.T) {
	tool := database.ToolInstance{
		ID:          1,
		Name:        "Production SSH",
		LogicalName: "prod-ssh",
		Enabled:     true,
		Settings: database.JSONB{
			"ssh_hosts": []interface{}{
				map[string]interface{}{"hostname": "web-1", "address": "10.0.0.1", "allow_write_commands": true},
			},
		},
		ToolType: database.ToolType{ID: 1, Name: "ssh"},
	}

	example := generateToolUsageExample(tool)

	if !strings.Contains(example, `"prod-ssh"`) {
		t.Errorf("expected logical name prod-ssh in SSH example, got: %s", example)
	}
	// Should NOT contain instance ID references
	if strings.Contains(example, "tool_instance_id") {
		t.Errorf("should not contain tool_instance_id reference, got: %s", example)
	}
}

func TestGenerateToolUsageExample_ZabbixUsesLogicalName(t *testing.T) {
	tool := database.ToolInstance{
		ID:          3,
		Name:        "Production Zabbix",
		LogicalName: "prod-zabbix",
		Settings:    database.JSONB{},
		ToolType:    database.ToolType{ID: 2, Name: "zabbix"},
	}

	example := generateToolUsageExample(tool)

	if !strings.Contains(example, `"prod-zabbix"`) {
		t.Errorf("expected logical name in Zabbix example, got: %s", example)
	}
	if strings.Contains(example, "tool_instance_id") {
		t.Errorf("should not contain tool_instance_id reference, got: %s", example)
	}
}

// --- generateSkillMd tool section tests ---

func TestGenerateSkillMd_ToolSectionShowsLogicalNames(t *testing.T) {
	// Test that the tool section header shows logical_name instead of ID
	tool := database.ToolInstance{
		ID:          1,
		Name:        "prod-ssh",
		LogicalName: "prod-ssh",
		Enabled:     true,
		Settings: database.JSONB{
			"ssh_hosts": []interface{}{
				map[string]interface{}{"hostname": "web-1", "address": "10.0.0.1"},
			},
		},
		ToolType: database.ToolType{ID: 1, Name: "ssh"},
	}

	example := generateToolUsageExample(tool)

	// Header format should include logical_name, not ID
	if strings.Contains(example, "ID:") {
		t.Errorf("tool section should not show numeric ID, got: %s", example)
	}
}

func TestGenerateToolUsageExample_ContainsGatewayCall(t *testing.T) {
	// Verify that generateToolUsageExample includes gateway_call examples
	tool := database.ToolInstance{
		ID:          1,
		Name:        "prod-ssh",
		LogicalName: "prod-ssh",
		Enabled:     true,
		Settings: database.JSONB{
			"ssh_hosts": []interface{}{
				map[string]interface{}{"hostname": "web-1", "address": "10.0.0.1"},
			},
		},
		ToolType: database.ToolType{ID: 1, Name: "ssh"},
	}

	example := generateToolUsageExample(tool)

	if !strings.Contains(example, "gateway_call") {
		t.Errorf("expected gateway_call in example, got: %s", example)
	}
}

func TestGenerateToolUsageExample_NoPythonImports(t *testing.T) {
	// Verify no Python import patterns remain in any tool type
	tools := []database.ToolInstance{
		{
			ID: 1, Name: "ssh-1", LogicalName: "ssh-1", Enabled: true,
			Settings: database.JSONB{
				"ssh_hosts": []interface{}{
					map[string]interface{}{"hostname": "h", "address": "1.2.3.4"},
				},
			},
			ToolType: database.ToolType{ID: 1, Name: "ssh"},
		},
		{
			ID: 2, Name: "zabbix-1", LogicalName: "zabbix-1",
			Settings: database.JSONB{},
			ToolType: database.ToolType{ID: 2, Name: "zabbix"},
		},
		{
			ID: 3, Name: "vm-1", LogicalName: "vm-1",
			Settings: database.JSONB{},
			ToolType: database.ToolType{ID: 3, Name: "victoria_metrics"},
		},
	}

	for _, tool := range tools {
		example := generateToolUsageExample(tool)
		if strings.Contains(example, "from ") && strings.Contains(example, " import ") {
			t.Errorf("tool type %s still has Python import pattern: %s", tool.ToolType.Name, example)
		}
		if strings.Contains(example, "tool_instance_id=") {
			t.Errorf("tool type %s still has tool_instance_id= pattern: %s", tool.ToolType.Name, example)
		}
	}
}

func TestGenerateToolUsageExample_Gitea(t *testing.T) {
	tool := database.ToolInstance{
		ID:          9,
		Name:        "git",
		LogicalName: "git",
		Settings:    database.JSONB{},
		ToolType:    database.ToolType{ID: 9, Name: "gitea"},
	}
	example := generateToolUsageExample(tool)
	for _, fn := range []string{"gitea.get_pull_request\"", "gitea.list_pull_request_files", "gitea.list_pull_request_commits", "gitea.get_pull_request_diff", "gitea.get_file", "gitea.list_pull_request_comments", "gitea.search_pull_requests", "create_pull_request_comment", "gitea.merge_pull_request"} {
		if !strings.Contains(example, fn) {
			t.Errorf("expected %s in the example, got: %s", fn, example)
		}
	}
	if strings.Contains(example, "%!") || !strings.Contains(example, `"git")`) {
		t.Errorf("bad format arguments in the example: %s", example)
	}
}

func TestExtractToolDetails_Gitea(t *testing.T) {
	tool := database.ToolInstance{
		Name: "git",
		Settings: database.JSONB{
			"gitea_url":           "https://git.example.com/",
			"gitea_token":         "secret",
			"gitea_allowed_repos": "Infra/Puppet\n# comment\nops/*",
		},
		ToolType: database.ToolType{Name: "gitea"},
	}
	details := extractToolDetails(tool)
	for _, want := range []string{"Instance: https://git.example.com (", "`infra/puppet`, `ops/*`", "Comments: disabled"} {
		if !strings.Contains(details, want) {
			t.Errorf("expected %q in details, got: %s", want, details)
		}
	}
	if strings.Contains(details, "secret") {
		t.Fatal("details must not contain the token")
	}
	tool.Settings["gitea_allow_comments"] = true
	if !strings.Contains(extractToolDetails(tool), "Comments: allowed") {
		t.Error("expected comments allowed")
	}
	if !strings.Contains(extractToolDetails(tool), "Merge: disabled") {
		t.Error("expected merge disabled by default")
	}
	tool.Settings["gitea_merge_targets"] = "ops/prometheus-rules:test rules/**/*.rule  # alerts\ninfra/puppet:preprod !.gocd.yaml\n"
	if d := extractToolDetails(tool); !strings.Contains(d, "Merge: allowed only into `ops/prometheus-rules:test`, `infra/puppet:preprod`") {
		t.Errorf("expected merge targets in details, got: %s", d)
	}
	tool.Settings["gitea_merge_targets"] = "infra/puppet:release#1 docs/** # comment\n# whole line\n"
	if d := extractToolDetails(tool); !strings.Contains(d, "Merge: allowed only into `infra/puppet:release#1`") {
		t.Errorf("a # inside a branch name is literal, got: %s", d)
	}
}

func TestGenerateToolUsageExample_GoogleDrive(t *testing.T) {
	tool := database.ToolInstance{
		ID:          10,
		Name:        "gdrive",
		LogicalName: "gdrive",
		Settings:    database.JSONB{},
		ToolType:    database.ToolType{ID: 10, Name: "google_drive"},
	}
	example := generateToolUsageExample(tool)
	for _, fn := range []string{"google_drive.search_files", "google_drive.read_file", "google_drive.sheets_get_values", "google_drive.sheets_append_rows", "sheets_update_values"} {
		if !strings.Contains(example, fn) {
			t.Errorf("expected %s in the example, got: %s", fn, example)
		}
	}
	if strings.Contains(example, "%!") || !strings.Contains(example, `"gdrive")`) {
		t.Errorf("bad format arguments in the example: %s", example)
	}
}

func TestExtractToolDetails_GoogleDrive(t *testing.T) {
	tool := database.ToolInstance{
		Name: "gdrive",
		Settings: database.JSONB{
			"gdrive_service_account_json": `{"type":"service_account","client_email":"bot@proj.iam.gserviceaccount.com","private_key":"-----BEGIN PRIVATE KEY-----\nSECRETKEY\n-----END PRIVATE KEY-----\n"}`,
		},
		ToolType: database.ToolType{Name: "google_drive"},
	}
	details := extractToolDetails(tool)
	for _, want := range []string{"Service account: bot@proj.iam.gserviceaccount.com", "Writes: disabled"} {
		if !strings.Contains(details, want) {
			t.Errorf("expected %q in details, got: %s", want, details)
		}
	}
	if strings.Contains(details, "SECRETKEY") {
		t.Fatal("details must not contain the private key")
	}
	tool.Settings["gdrive_allow_writes"] = true
	tool.Settings["gdrive_impersonate_user"] = "ops@example.com"
	d := extractToolDetails(tool)
	if !strings.Contains(d, "Writes: allowed") || !strings.Contains(d, "Acts as: ops@example.com") {
		t.Errorf("details = %s", d)
	}
	tool.Settings["gdrive_service_account_json"] = "********"
	if strings.Contains(extractToolDetails(tool), "Service account:") {
		t.Error("a masked key must not produce an email line")
	}
}

func TestGenerateToolUsageExample_GitHub(t *testing.T) {
	tool := database.ToolInstance{
		ID:          10,
		Name:        "gh",
		LogicalName: "gh",
		Settings:    database.JSONB{},
		ToolType:    database.ToolType{ID: 10, Name: "github"},
	}
	example := generateToolUsageExample(tool)
	for _, fn := range []string{"github.get_pull_request\"", "github.list_pull_request_files", "github.get_pull_request_diff", "github.get_file", "github.list_pull_request_comments", "github.search_pull_requests", "create_pull_request_comment"} {
		if !strings.Contains(example, fn) {
			t.Errorf("expected %s in the example, got: %s", fn, example)
		}
	}
	if strings.Contains(example, "%!") || !strings.Contains(example, `"gh")`) {
		t.Errorf("bad format arguments in the example: %s", example)
	}
}

func TestExtractToolDetails_GitHub(t *testing.T) {
	tool := database.ToolInstance{
		Name: "gh",
		Settings: database.JSONB{
			"github_token":         "secret",
			"github_allowed_repos": "Infra/Terraform\ninfra/*",
		},
		ToolType: database.ToolType{Name: "github"},
	}
	details := extractToolDetails(tool)
	for _, want := range []string{"Instance: https://github.com (", "`infra/terraform`, `infra/*`", "Comments: disabled"} {
		if !strings.Contains(details, want) {
			t.Errorf("expected %q in details, got: %s", want, details)
		}
	}
	if strings.Contains(details, "secret") {
		t.Fatal("details must not contain the token")
	}
	tool.Settings["github_url"] = "https://ghe.example.com/api/v3/"
	tool.Settings["github_allow_comments"] = true
	d := extractToolDetails(tool)
	if !strings.Contains(d, "Instance: https://ghe.example.com (") || !strings.Contains(d, "Comments: allowed") {
		t.Errorf("unexpected details: %s", d)
	}
}
