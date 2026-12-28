package tools

// ToolTypeSchema defines the configuration schema for a tool type
type ToolTypeSchema struct {
	Name           string         `json:"name"`
	Description    string         `json:"description"`
	Version        string         `json:"version"`
	SettingsSchema SettingsSchema `json:"settings_schema"`
	Functions      []ToolFunction `json:"functions"`
}

// SettingsSchema defines the JSON schema for tool settings
type SettingsSchema struct {
	Type       string                    `json:"type"`
	Required   []string                  `json:"required,omitempty"`
	Properties map[string]PropertySchema `json:"properties"`
}

// PropertySchema defines a single property in the settings schema
type PropertySchema struct {
	Type        string      `json:"type"`
	Description string      `json:"description,omitempty"`
	Default     interface{} `json:"default,omitempty"`
	Secret      bool        `json:"secret,omitempty"`
	Format      string      `json:"format,omitempty"`
	Advanced    bool        `json:"advanced,omitempty"`
	Warning     string      `json:"warning,omitempty"`
	Enum        []string    `json:"enum,omitempty"`
	Minimum     *int        `json:"minimum,omitempty"`
	Maximum     *int        `json:"maximum,omitempty"`
	MinItems    *int        `json:"minItems,omitempty"`
	Example     interface{} `json:"example,omitempty"`
	Items       *ItemSchema `json:"items,omitempty"`
}

// ItemSchema defines the schema for array items
type ItemSchema struct {
	Type       string                    `json:"type"`
	Required   []string                  `json:"required,omitempty"`
	Properties map[string]PropertySchema `json:"properties,omitempty"`
}

// ToolFunction describes a function provided by a tool
type ToolFunction struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Parameters  string `json:"parameters,omitempty"`
	Returns     string `json:"returns,omitempty"`
}

// Helper to create int pointer
func intPtr(i int) *int {
	return &i
}

// GetToolSchemas returns all tool type schemas
func GetToolSchemas() map[string]ToolTypeSchema {
	return map[string]ToolTypeSchema{
		"ssh":              getSSHSchema(),
		"zabbix":           getZabbixSchema(),
		"victoria_metrics": getVictoriaMetricsSchema(),
		"grafana":          getGrafanaSchema(),
		"catchpoint":       getCatchpointSchema(),
		"postgresql":       getPostgreSQLSchema(),
		"clickhouse":       getClickHouseSchema(),
		"pagerduty":        getPagerDutySchema(),
		"netbox":           getNetBoxSchema(),
		"kubernetes":       getK8sSchema(),
		"jira":             getJiraSchema(),
		"gitea":            getGiteaSchema(),
		"github":           getGitHubSchema(),
		"google_drive":     getGoogleDriveSchema(),
		"git_repo":         getGitRepoSchema(),
	}
}

// GetToolSchema returns the schema for a specific tool type
func GetToolSchema(name string) (ToolTypeSchema, bool) {
	schemas := GetToolSchemas()
	schema, ok := schemas[name]
	return schema, ok
}

func getSSHSchema() ToolTypeSchema {
	return ToolTypeSchema{
		Name:        "ssh",
		Description: "SSH remote command execution tool. Execute commands across multiple servers in parallel with per-host configuration, jumphost support, and read-only mode for security.",
		Version:     "3.0.0",
		SettingsSchema: SettingsSchema{
			Type:     "object",
			Required: []string{},
			Properties: map[string]PropertySchema{
				"ssh_keys": {
					Type:        "array",
					Description: "SSH private keys with unique names. Keys are managed via the SSH Keys API.",
					Items: &ItemSchema{
						Type:     "object",
						Required: []string{"id", "name", "private_key"},
						Properties: map[string]PropertySchema{
							"id": {
								Type:        "string",
								Description: "Unique identifier for the key (UUID)",
							},
							"name": {
								Type:        "string",
								Description: "Unique display name for the key",
							},
							"private_key": {
								Type:        "string",
								Description: "SSH private key content (PEM format)",
								Secret:      true,
								Format:      "textarea",
							},
							"is_default": {
								Type:        "boolean",
								Description: "Whether this is the default key for all hosts",
								Default:     false,
							},
							"created_at": {
								Type:        "string",
								Description: "Timestamp when key was created",
							},
						},
					},
				},
				"ssh_hosts": {
					Type:        "array",
					Description: "List of SSH host configurations",
					Items: &ItemSchema{
						Type:     "object",
						Required: []string{"hostname", "address"},
						Properties: map[string]PropertySchema{
							"hostname": {
								Type:        "string",
								Description: "Display name for this host (e.g., 'web-prod-1')",
								Example:     "web-prod-1",
							},
							"address": {
								Type:        "string",
								Description: "Connection address (IP or FQDN)",
								Example:     "192.168.1.10",
							},
							"user": {
								Type:        "string",
								Description: "SSH username",
								Default:     "root",
								Advanced:    true,
							},
							"port": {
								Type:        "integer",
								Description: "SSH port",
								Default:     22,
								Minimum:     intPtr(1),
								Maximum:     intPtr(65535),
								Advanced:    true,
							},
							"key_id": {
								Type:        "string",
								Description: "ID of the SSH key to use for this host (uses default key if empty)",
								Advanced:    true,
							},
							"jumphost_address": {
								Type:        "string",
								Description: "Bastion/jumphost address (leave empty for direct connection)",
								Advanced:    true,
							},
							"jumphost_user": {
								Type:        "string",
								Description: "Jumphost SSH username (defaults to host user)",
								Advanced:    true,
							},
							"jumphost_port": {
								Type:        "integer",
								Description: "Jumphost SSH port",
								Default:     22,
								Minimum:     intPtr(1),
								Maximum:     intPtr(65535),
								Advanced:    true,
							},
							"allow_write_commands": {
								Type:        "boolean",
								Description: "Allow write/destructive commands (WARNING: security risk)",
								Default:     false,
								Advanced:    true,
								Warning:     "Enabling this allows destructive commands like rm, mv, kill, etc.",
							},
						},
					},
				},
				"ssh_command_timeout": {
					Type:        "integer",
					Description: "Timeout in seconds for each command execution",
					Default:     30,
					Minimum:     intPtr(5),
					Maximum:     intPtr(600),
					Advanced:    true,
				},
				"ssh_connection_timeout": {
					Type:        "integer",
					Description: "Timeout in seconds for SSH connection establishment",
					Default:     10,
					Minimum:     intPtr(5),
					Maximum:     intPtr(60),
					Advanced:    true,
				},
				"ssh_known_hosts_policy": {
					Type:        "string",
					Enum:        []string{"strict", "auto_add", "ignore"},
					Description: "SSH known hosts verification policy",
					Default:     "auto_add",
					Advanced:    true,
				},
				"ssh_debug": {
					Type:        "boolean",
					Description: "Enable debug logging",
					Default:     false,
					Advanced:    true,
				},
				"read_host_document": {
					Type:        "boolean",
					Description: "Read the host document (/etc/agents and /etc/agents.d, see etc-agents.org) on the first command that an incident runs on a host, and return it to the agent with the command result. If the first command is a write command, it is held once so that the agent reads the document first.",
					Default:     true,
					Advanced:    true,
				},
				"allow_adhoc_connections": {
					Type:        "boolean",
					Description: "Allow SSH connections to servers not in the ssh_hosts list. The agent can connect to any server using default credentials.",
					Default:     false,
				},
				"adhoc_default_user": {
					Type:        "string",
					Description: "Default SSH username for ad-hoc connections",
					Default:     "root",
					Advanced:    true,
				},
				"adhoc_default_port": {
					Type:        "integer",
					Description: "Default SSH port for ad-hoc connections",
					Default:     22,
					Minimum:     intPtr(1),
					Maximum:     intPtr(65535),
					Advanced:    true,
				},
				"adhoc_allow_write_commands": {
					Type:        "boolean",
					Description: "Allow write/destructive commands on ad-hoc connections (WARNING: security risk)",
					Default:     false,
					Advanced:    true,
					Warning:     "Enabling this allows destructive commands like rm, mv, kill on any server the agent connects to.",
				},
				"ssh_allowed_commands": {
					Type:        "string",
					Format:      "textarea",
					Description: "Allowed commands: one pattern per line, also allowed on read-only hosts. A pattern matches the whole command; a last word \"*\" allows any arguments, \"*\" in a word matches any characters. Commands with $ ` < > & ( ) { } \\ never match. Lines starting with # are comments.",
					Example:     "systemctl restart nginx\njournalctl -u nginx *\nsudo systemctl reload haproxy",
					Advanced:    true,
					Warning:     "Each pattern lets the agent run that command on every host of this tool without write access.",
				},
				"ssh_denied_commands": {
					Type:        "string",
					Format:      "textarea",
					Description: "Denied commands: one pattern per line, blocked on every host, also hosts with write commands allowed. A pattern matches the start of the command after sudo and the program path (\"reboot\" denies \"sudo /sbin/reboot now\"). A guard rail, not a sandbox: with write access a shell can hide a command (sh -c).",
					Example:     "reboot\nshutdown\nrm -rf *\nsystemctl stop *",
					Advanced:    true,
				},
			},
		},
		Functions: []ToolFunction{
			{
				Name:        "execute_command",
				Description: "Execute a command on all or specified servers in parallel. Commands are validated against read-only mode (blocks rm, mv, kill, etc. by default).",
				Parameters:  "command: str - The shell command to execute; servers: list[str] - Optional list of hostnames to target (defaults to all)",
				Returns:     "JSON string with per-server results: {results: [{server, success, stdout, stderr, exit_code, duration_ms, host_document?}], summary: {total, succeeded, failed}}. host_document is present on the first command on a host that has an /etc/agents file: text that the host's administrators wrote for agents. Read it before you change anything on that host.",
			},
			{
				Name:        "test_connectivity",
				Description: "Test SSH connectivity to specified or all configured servers (including through jumphosts if configured). When ad-hoc connections are enabled, can test connectivity to any server.",
				Parameters:  "servers: list[str] - Optional list of server hostnames/addresses to test (defaults to all configured servers)",
				Returns:     "JSON string with connectivity status: {results: [{server, reachable, error}], summary: {total, reachable, unreachable}}",
			},
			{
				Name:        "get_server_info",
				Description: "Get basic system information (hostname, OS, uptime) from all servers",
				Parameters:  "None",
				Returns:     "JSON string with server info: {results: [{server, success, stdout, stderr}]}",
			},
		},
	}
}

func getZabbixSchema() ToolTypeSchema {
	return ToolTypeSchema{
		Name:        "zabbix",
		Description: "Zabbix monitoring integration. Query hosts, problems, triggers, items, and history data from your Zabbix server.",
		Version:     "1.0.0",
		SettingsSchema: SettingsSchema{
			Type:     "object",
			Required: []string{"zabbix_url"},
			Properties: map[string]PropertySchema{
				"zabbix_url": {
					Type:        "string",
					Description: "Zabbix server URL (e.g., http://zabbix.example.com/api_jsonrpc.php)",
					Example:     "http://zabbix.example.com/api_jsonrpc.php",
				},
				"auth_method": {
					Type:        "string",
					Description: "Authentication method",
					Enum:        []string{"token", "credentials"},
					Default:     "token",
				},
				"zabbix_token": {
					Type:        "string",
					Description: "Zabbix API token (recommended)",
					Secret:      true,
				},
				"zabbix_username": {
					Type:        "string",
					Description: "Zabbix username (if using credentials auth)",
					Advanced:    true,
				},
				"zabbix_password": {
					Type:        "string",
					Description: "Zabbix password (if using credentials auth)",
					Secret:      true,
					Advanced:    true,
				},
				"zabbix_timeout": {
					Type:        "integer",
					Description: "API request timeout in seconds",
					Default:     30,
					Minimum:     intPtr(5),
					Maximum:     intPtr(300),
					Advanced:    true,
				},
				"zabbix_verify_ssl": {
					Type:        "boolean",
					Description: "Verify SSL certificates",
					Default:     true,
					Advanced:    true,
				},
			},
		},
		Functions: []ToolFunction{
			{
				Name:        "get_hosts",
				Description: "Get hosts from Zabbix monitoring system",
				Parameters:  "output, filter, search, limit",
				Returns:     "JSON array of host objects",
			},
			{
				Name:        "get_problems",
				Description: "Get current problems/alerts from Zabbix",
				Parameters:  "recent, severity_min, hostids, limit",
				Returns:     "JSON array of problem objects",
			},
			{
				Name:        "get_history",
				Description: "Get metric history data from Zabbix",
				Parameters:  "itemids (required), history, time_from, time_till, limit, sortfield, sortorder",
				Returns:     "JSON array of history records",
			},
			{
				Name:        "get_items",
				Description: "Get items (metrics) from Zabbix",
				Parameters:  "hostids, search, output, limit",
				Returns:     "JSON array of item objects",
			},
			{
				Name:        "get_triggers",
				Description: "Get triggers from Zabbix",
				Parameters:  "hostids, only_true, min_severity, output",
				Returns:     "JSON array of trigger objects",
			},
			{
				Name:        "api_request",
				Description: "Make a raw Zabbix API request",
				Parameters:  "method (required), params",
				Returns:     "Raw API response",
			},
		},
	}
}

func getVictoriaMetricsSchema() ToolTypeSchema {
	return ToolTypeSchema{
		Name:        "victoria_metrics",
		Description: "VictoriaMetrics time-series database integration. Query metrics using PromQL, explore label values and series metadata.",
		Version:     "1.0.0",
		SettingsSchema: SettingsSchema{
			Type:     "object",
			Required: []string{"vm_url"},
			Properties: map[string]PropertySchema{
				"vm_url": {
					Type:        "string",
					Description: "VictoriaMetrics server URL (e.g., https://victoriametrics.example.com)",
					Example:     "https://victoriametrics.example.com",
				},
				"vm_auth_method": {
					Type:        "string",
					Description: "Authentication method",
					Enum:        []string{"none", "bearer_token", "basic_auth"},
					Default:     "bearer_token",
				},
				"vm_bearer_token": {
					Type:        "string",
					Description: "Bearer token for authentication",
					Secret:      true,
				},
				"vm_username": {
					Type:        "string",
					Description: "Username for basic auth (if using basic_auth method)",
					Advanced:    true,
				},
				"vm_password": {
					Type:        "string",
					Description: "Password for basic auth (if using basic_auth method)",
					Secret:      true,
					Advanced:    true,
				},
				"vm_verify_ssl": {
					Type:        "boolean",
					Description: "Verify SSL certificates",
					Default:     true,
					Advanced:    true,
				},
				"vm_timeout": {
					Type:        "integer",
					Description: "API request timeout in seconds",
					Default:     30,
					Minimum:     intPtr(5),
					Maximum:     intPtr(300),
					Advanced:    true,
				},
			},
		},
		Functions: []ToolFunction{
			{
				Name:        "instant_query",
				Description: "Execute a PromQL instant query",
				Parameters:  "query (required), time, step, timeout",
				Returns:     "JSON with resultType and result array",
			},
			{
				Name:        "range_query",
				Description: "Execute a PromQL range query",
				Parameters:  "query (required), start (required), end (required), step (required), timeout",
				Returns:     "JSON with resultType and result array (matrix)",
			},
			{
				Name:        "label_values",
				Description: "Get label values for a given label name",
				Parameters:  "label_name (required), match, start, end",
				Returns:     "JSON array of label values",
			},
			{
				Name:        "series",
				Description: "Find series matching a label set",
				Parameters:  "match (required), start, end",
				Returns:     "JSON array of series label sets",
			},
			{
				Name:        "api_request",
				Description: "Make a generic HTTP request to VictoriaMetrics API",
				Parameters:  "path (required), method, params",
				Returns:     "Raw API response data",
			},
		},
	}
}

func getGrafanaSchema() ToolTypeSchema {
	return ToolTypeSchema{
		Name:        "grafana",
		Description: "Grafana observability platform integration. Search dashboards, query data sources (Prometheus, Loki) via proxy, manage alerts and silences, and create annotations.",
		Version:     "1.0.0",
		SettingsSchema: SettingsSchema{
			Type:     "object",
			Required: []string{"grafana_url", "grafana_api_token"},
			Properties: map[string]PropertySchema{
				"grafana_url": {
					Type:        "string",
					Description: "Grafana server URL (e.g., https://grafana.example.com)",
					Example:     "https://grafana.example.com",
				},
				"grafana_api_token": {
					Type:        "string",
					Description: "Grafana API token (Service Account token recommended)",
					Secret:      true,
				},
				"grafana_allow_writes": {
					Type:        "boolean",
					Description: "Allow write operations (silence_alert, create_annotation). Off by default.",
					Default:     false,
					Warning:     "The agent can then silence alerts and create annotations in this Grafana without asking you first.",
				},
				"grafana_verify_ssl": {
					Type:        "boolean",
					Description: "Verify SSL certificates",
					Default:     true,
					Advanced:    true,
				},
				"grafana_timeout": {
					Type:        "integer",
					Description: "API request timeout in seconds",
					Default:     30,
					Minimum:     intPtr(5),
					Maximum:     intPtr(300),
					Advanced:    true,
				},
			},
		},
		Functions: []ToolFunction{
			{
				Name:        "search_dashboards",
				Description: "Search and list Grafana dashboards by query, tag, or folder",
				Parameters:  "query, tag, type (dash-db|dash-folder), folder_id, limit",
				Returns:     "JSON array of dashboard search results",
			},
			{
				Name:        "get_dashboard",
				Description: "Get a full dashboard model by UID",
				Parameters:  "uid (required)",
				Returns:     "JSON dashboard object with metadata and panels",
			},
			{
				Name:        "get_dashboard_panels",
				Description: "Get a summary list of panels from a dashboard",
				Parameters:  "uid (required)",
				Returns:     "JSON array of panel summaries (id, title, type, datasource)",
			},
			{
				Name:        "get_alert_rules",
				Description: "List all provisioned alert rules from Grafana Unified Alerting",
				Parameters:  "None",
				Returns:     "JSON array of alert rule objects",
			},
			{
				Name:        "get_alert_instances",
				Description: "Get firing and pending alert instances from Grafana Alertmanager",
				Parameters:  "filter, silenced, inhibited, active",
				Returns:     "JSON array of alert instance objects",
			},
			{
				Name:        "get_alert_rule",
				Description: "Get a specific alert rule by UID",
				Parameters:  "uid (required)",
				Returns:     "JSON alert rule object with full definition",
			},
			{
				Name:        "silence_alert",
				Description: "Create a silence in Grafana Alertmanager. Requires grafana_allow_writes=true on the connector.",
				Parameters:  "matchers (required), starts_at (required), ends_at (required), created_by (required), comment (required)",
				Returns:     "JSON with silence ID",
			},
			{
				Name:        "list_data_sources",
				Description: "List all configured data sources in Grafana",
				Parameters:  "None",
				Returns:     "JSON array of data source objects (uid, name, type, url)",
			},
			{
				Name:        "query_data_source",
				Description: "Query a data source via the Grafana unified query API",
				Parameters:  "datasource_uid (required), queries (required), from, to",
				Returns:     "JSON query results",
			},
			{
				Name:        "query_prometheus",
				Description: "Query a Prometheus-type data source via Grafana proxy (instant or range)",
				Parameters:  "datasource_uid (required), expr (required), start, end, step, instant, range, from, to",
				Returns:     "JSON Prometheus query results",
			},
			{
				Name:        "query_loki",
				Description: "Query a Loki-type data source via Grafana proxy (log queries)",
				Parameters:  "datasource_uid (required), expr (required), limit, direction, start, end, from, to",
				Returns:     "JSON Loki query results",
			},
			{
				Name:        "create_annotation",
				Description: "Create an annotation on a Grafana dashboard or globally. Requires grafana_allow_writes=true on the connector.",
				Parameters:  "text (required), dashboard_id, panel_id, tags, time, time_end",
				Returns:     "JSON with annotation ID",
			},
			{
				Name:        "get_annotations",
				Description: "List annotations with optional filters",
				Parameters:  "from, to, dashboard_id, panel_id, tags, limit, type (annotation|alert)",
				Returns:     "JSON array of annotation objects",
			},
		},
	}
}

func getCatchpointSchema() ToolTypeSchema {
	return ToolTypeSchema{
		Name:        "catchpoint",
		Description: "Catchpoint Digital Experience Monitoring integration. Query test performance, alerts, errors, nodes, and internet outages from the Catchpoint API.",
		Version:     "1.0.0",
		SettingsSchema: SettingsSchema{
			Type:     "object",
			Required: []string{"catchpoint_api_token"},
			Properties: map[string]PropertySchema{
				"catchpoint_url": {
					Type:        "string",
					Description: "Catchpoint API base URL",
					Default:     "https://io.catchpoint.com/api",
				},
				"catchpoint_api_token": {
					Type:        "string",
					Description: "Catchpoint API bearer token (static JWT)",
					Secret:      true,
				},
				"catchpoint_allow_writes": {
					Type:        "boolean",
					Description: "Allow write operations (acknowledge_alerts, run_instant_test). Off by default.",
					Default:     false,
					Warning:     "The agent can then acknowledge, assign and drop alerts and run instant tests without asking you first.",
				},
				"catchpoint_verify_ssl": {
					Type:        "boolean",
					Description: "Verify SSL certificates",
					Default:     true,
					Advanced:    true,
				},
				"catchpoint_timeout": {
					Type:        "integer",
					Description: "API request timeout in seconds",
					Default:     30,
					Minimum:     intPtr(5),
					Maximum:     intPtr(300),
					Advanced:    true,
				},
			},
		},
		Functions: []ToolFunction{
			{
				Name:        "get_alerts",
				Description: "Get test alerts from Catchpoint",
				Parameters:  "severity, start_time, end_time, test_ids, page_number, page_size",
				Returns:     "JSON array of alert objects",
			},
			{
				Name:        "get_alert_details",
				Description: "Get detailed information for specific alerts",
				Parameters:  "alert_ids (required)",
				Returns:     "JSON alert detail objects",
			},
			{
				Name:        "get_test_performance",
				Description: "Get aggregated test performance metrics",
				Parameters:  "test_ids (required), start_time, end_time, metrics, dimensions",
				Returns:     "JSON with aggregated performance data",
			},
			{
				Name:        "get_test_performance_raw",
				Description: "Get raw test performance data points (max 1 hour per call; without start_time/end_time returns the last hour)",
				Parameters:  "test_ids (required), start_time, end_time, node_ids, page_number, page_size",
				Returns:     "JSON with raw performance data points",
			},
			{
				Name:        "get_tests",
				Description: "List tests from Catchpoint",
				Parameters:  "test_ids, test_type, folder_id, status, page_number, page_size",
				Returns:     "JSON array of test objects",
			},
			{
				Name:        "get_test_details",
				Description: "Get detailed configuration for specific tests",
				Parameters:  "test_ids (required)",
				Returns:     "JSON test detail objects",
			},
			{
				Name:        "get_test_errors",
				Description: "Get raw test error data",
				Parameters:  "test_ids, start_time, end_time, page_number, page_size",
				Returns:     "JSON array of test error records",
			},
			{
				Name:        "get_internet_outages",
				Description: "Get internet outage data from Catchpoint Internet Weather",
				Parameters:  "start_time, end_time, asn, country, page_number, page_size",
				Returns:     "JSON array of outage objects",
			},
			{
				Name:        "get_nodes",
				Description: "List all Catchpoint monitoring nodes",
				Parameters:  "page_number, page_size",
				Returns:     "JSON array of node objects",
			},
			{
				Name:        "get_node_alerts",
				Description: "Get alerts for specific monitoring nodes",
				Parameters:  "node_ids, start_time, end_time, page_number, page_size",
				Returns:     "JSON array of node alert objects",
			},
			{
				Name:        "acknowledge_alerts",
				Description: "Acknowledge, assign, or drop test alerts. Requires catchpoint_allow_writes=true on the connector.",
				Parameters:  "alert_ids (required), action (required: acknowledge/assign/drop), assignee",
				Returns:     "JSON confirmation of alert action",
			},
			{
				Name:        "run_instant_test",
				Description: "Trigger an instant (on-demand) test execution. Requires catchpoint_allow_writes=true on the connector.",
				Parameters:  "test_id (required)",
				Returns:     "JSON with instant test execution result",
			},
		},
	}
}

func getClickHouseSchema() ToolTypeSchema {
	return ToolTypeSchema{
		Name:        "clickhouse",
		Description: "ClickHouse OLAP database integration for read-only queries and system diagnostics. Execute SELECT queries, inspect schema, analyze running queries, merges, replication, and cluster topology.",
		Version:     "1.0.0",
		SettingsSchema: SettingsSchema{
			Type:     "object",
			Required: []string{"ch_host", "ch_database", "ch_username", "ch_password"},
			Properties: map[string]PropertySchema{
				"ch_host": {
					Type:        "string",
					Description: "ClickHouse server hostname or IP address",
					Example:     "clickhouse.example.com",
				},
				"ch_port": {
					Type:        "integer",
					Description: "ClickHouse native protocol port (not the HTTP port). Leave empty to use 9000, or 9440 when SSL is enabled",
					Default:     9000,
					Minimum:     intPtr(1),
					Maximum:     intPtr(65535),
				},
				"ch_database": {
					Type:        "string",
					Description: "Default database name to connect to",
					Example:     "default",
				},
				"ch_username": {
					Type:        "string",
					Description: "Database username",
				},
				"ch_password": {
					Type:        "string",
					Description: "Database password",
					Secret:      true,
				},
				"ch_ssl_enabled": {
					Type:        "boolean",
					Description: "Enable SSL/TLS for the connection",
					Default:     false,
					Advanced:    true,
				},
				"ch_timeout": {
					Type:        "integer",
					Description: "Query timeout in seconds",
					Default:     30,
					Minimum:     intPtr(5),
					Maximum:     intPtr(300),
					Advanced:    true,
				},
			},
		},
		Functions: []ToolFunction{
			{
				Name:        "execute_query",
				Description: "Execute a read-only SQL query (SELECT, WITH, SHOW, DESCRIBE, EXPLAIN, EXISTS only)",
				Parameters:  "query (required), limit, timeout_seconds",
				Returns:     "JSON array of row objects",
			},
			{
				Name:        "show_databases",
				Description: "List all databases on the ClickHouse server",
				Parameters:  "",
				Returns:     "JSON array of database names",
			},
			{
				Name:        "show_tables",
				Description: "List tables in a database",
				Parameters:  "database",
				Returns:     "JSON array of table names",
			},
			{
				Name:        "describe_table",
				Description: "Get column definitions and types for a table",
				Parameters:  "table_name (required), database",
				Returns:     "JSON array of column objects",
			},
			{
				Name:        "get_query_log",
				Description: "Get recent queries from system.query_log",
				Parameters:  "min_duration_ms, limit, query_kind",
				Returns:     "JSON array of query log entries",
			},
			{
				Name:        "get_running_queries",
				Description: "Get currently running queries from system.processes",
				Parameters:  "min_elapsed_seconds",
				Returns:     "JSON array of running query objects",
			},
			{
				Name:        "get_merges",
				Description: "Get active merge operations from system.merges",
				Parameters:  "table, database",
				Returns:     "JSON array of merge objects",
			},
			{
				Name:        "get_replication_status",
				Description: "Get replication queue status from system.replication_queue",
				Parameters:  "table, database",
				Returns:     "JSON array of replication queue entries",
			},
			{
				Name:        "get_parts_info",
				Description: "Get parts information from system.parts for a table",
				Parameters:  "table_name (required), database, active_only",
				Returns:     "JSON array of part objects",
			},
			{
				Name:        "get_cluster_info",
				Description: "Get cluster topology from system.clusters",
				Parameters:  "cluster",
				Returns:     "JSON array of cluster node objects",
			},
		},
	}
}

func getPostgreSQLSchema() ToolTypeSchema {
	return ToolTypeSchema{
		Name:        "postgresql",
		Description: "PostgreSQL database integration for read-only queries and diagnostics. Execute SELECT queries, inspect schema, analyze performance, and monitor database health.",
		Version:     "1.0.0",
		SettingsSchema: SettingsSchema{
			Type:     "object",
			Required: []string{"pg_host", "pg_database", "pg_username", "pg_password"},
			Properties: map[string]PropertySchema{
				"pg_host": {
					Type:        "string",
					Description: "PostgreSQL server hostname or IP address",
					Example:     "db.example.com",
				},
				"pg_port": {
					Type:        "integer",
					Description: "PostgreSQL server port",
					Default:     5432,
					Minimum:     intPtr(1),
					Maximum:     intPtr(65535),
				},
				"pg_database": {
					Type:        "string",
					Description: "Database name to connect to",
					Example:     "myapp_production",
				},
				"pg_username": {
					Type:        "string",
					Description: "Database username",
				},
				"pg_password": {
					Type:        "string",
					Description: "Database password",
					Secret:      true,
				},
				"pg_ssl_mode": {
					Type:        "string",
					Description: "SSL connection mode",
					Enum:        []string{"disable", "require", "verify-ca", "verify-full"},
					Default:     "require",
					Advanced:    true,
				},
				"pg_timeout": {
					Type:        "integer",
					Description: "Query timeout in seconds",
					Default:     30,
					Minimum:     intPtr(5),
					Maximum:     intPtr(300),
					Advanced:    true,
				},
			},
		},
		Functions: []ToolFunction{
			{
				Name:        "execute_query",
				Description: "Execute a read-only SQL query (SELECT only)",
				Parameters:  "query (required), limit",
				Returns:     "JSON array of row objects",
			},
			{
				Name:        "list_tables",
				Description: "List tables in a schema with row estimates",
				Parameters:  "schema",
				Returns:     "JSON array of table objects",
			},
			{
				Name:        "describe_table",
				Description: "Get column definitions for a table",
				Parameters:  "table_name (required), schema",
				Returns:     "JSON array of column objects",
			},
			{
				Name:        "get_indexes",
				Description: "Get indexes for a table",
				Parameters:  "table_name (required), schema",
				Returns:     "JSON array of index objects",
			},
			{
				Name:        "get_table_stats",
				Description: "Get table statistics (scans, tuples, vacuum info)",
				Parameters:  "table_name, schema",
				Returns:     "JSON array of table stat objects",
			},
			{
				Name:        "explain_query",
				Description: "Get query execution plan without running the query",
				Parameters:  "query (required)",
				Returns:     "JSON execution plan",
			},
			{
				Name:        "get_active_queries",
				Description: "Get currently running queries from pg_stat_activity",
				Parameters:  "include_idle, min_duration_seconds",
				Returns:     "JSON array of active query objects",
			},
			{
				Name:        "get_locks",
				Description: "Get current lock information with blocking details",
				Parameters:  "blocked_only",
				Returns:     "JSON array of lock objects",
			},
			{
				Name:        "get_replication_status",
				Description: "Get streaming replication status and lag",
				Parameters:  "",
				Returns:     "JSON array of replication slot objects",
			},
			{
				Name:        "get_database_stats",
				Description: "Get database-level statistics and cache hit ratio",
				Parameters:  "",
				Returns:     "JSON object with database stats",
			},
		},
	}
}

func getPagerDutySchema() ToolTypeSchema {
	return ToolTypeSchema{
		Name:        "pagerduty",
		Description: "PagerDuty incident management integration. Query and manage incidents, services, on-call schedules, escalation policies, and send events via the PagerDuty API.",
		Version:     "1.0.0",
		SettingsSchema: SettingsSchema{
			Type:     "object",
			Required: []string{"pagerduty_api_token"},
			Properties: map[string]PropertySchema{
				"pagerduty_api_token": {
					Type:        "string",
					Description: "PagerDuty REST API token (v2)",
					Secret:      true,
				},
				"pagerduty_url": {
					Type:        "string",
					Description: "PagerDuty API base URL",
					Default:     "https://api.pagerduty.com",
				},
				"pagerduty_allow_writes": {
					Type:        "boolean",
					Description: "Allow write operations (acknowledge_incident, resolve_incident, reassign_incident, add_incident_note, send_event). Off by default.",
					Default:     false,
					Warning:     "The agent can then acknowledge, resolve and reassign incidents, add notes and send events without asking you first.",
				},
				"pagerduty_verify_ssl": {
					Type:        "boolean",
					Description: "Verify SSL certificates",
					Default:     true,
					Advanced:    true,
				},
				"pagerduty_timeout": {
					Type:        "integer",
					Description: "API request timeout in seconds",
					Default:     30,
					Minimum:     intPtr(5),
					Maximum:     intPtr(300),
					Advanced:    true,
				},
			},
		},
		Functions: []ToolFunction{
			{
				Name:        "get_incidents",
				Description: "List incidents with filters (status, urgency, service, date range)",
				Parameters:  "statuses, urgencies, service_ids, since, until, sort_by, limit, offset",
				Returns:     "JSON array of incident objects",
			},
			{
				Name:        "get_incident",
				Description: "Get incident details by ID",
				Parameters:  "incident_id (required)",
				Returns:     "JSON incident object with full details",
			},
			{
				Name:        "get_incident_notes",
				Description: "Get notes/timeline for an incident",
				Parameters:  "incident_id (required)",
				Returns:     "JSON array of note objects",
			},
			{
				Name:        "get_incident_alerts",
				Description: "Get alerts grouped under an incident",
				Parameters:  "incident_id (required)",
				Returns:     "JSON array of alert objects",
			},
			{
				Name:        "get_services",
				Description: "List services",
				Parameters:  "query, limit, offset",
				Returns:     "JSON array of service objects",
			},
			{
				Name:        "get_on_calls",
				Description: "Get current on-call users by schedule or escalation policy",
				Parameters:  "schedule_ids, escalation_policy_ids, since, until",
				Returns:     "JSON array of on-call objects",
			},
			{
				Name:        "get_escalation_policies",
				Description: "List escalation policies",
				Parameters:  "query, limit, offset",
				Returns:     "JSON array of escalation policy objects",
			},
			{
				Name:        "list_recent_changes",
				Description: "List recent changes across services",
				Parameters:  "since, until, limit, offset",
				Returns:     "JSON array of recent change objects",
			},
			{
				Name:        "acknowledge_incident",
				Description: "Acknowledge an incident. Requires pagerduty_allow_writes=true on the connector.",
				Parameters:  "incident_id (required), requester_email (required)",
				Returns:     "JSON updated incident object",
			},
			{
				Name:        "resolve_incident",
				Description: "Resolve an incident. Requires pagerduty_allow_writes=true on the connector.",
				Parameters:  "incident_id (required), requester_email (required)",
				Returns:     "JSON updated incident object",
			},
			{
				Name:        "reassign_incident",
				Description: "Reassign an incident to a different user or escalation policy. Requires pagerduty_allow_writes=true on the connector.",
				Parameters:  "incident_id (required), requester_email (required), assignee_ids, escalation_policy_id",
				Returns:     "JSON updated incident object",
			},
			{
				Name:        "add_incident_note",
				Description: "Add a note to an incident. Requires pagerduty_allow_writes=true on the connector.",
				Parameters:  "incident_id (required), requester_email (required), content (required)",
				Returns:     "JSON note object",
			},
			{
				Name:        "send_event",
				Description: "Send trigger/acknowledge/resolve events via Events API v2. Requires pagerduty_allow_writes=true on the connector.",
				Parameters:  "routing_key (required), event_action (required: trigger/acknowledge/resolve), dedup_key, summary, source, severity, component, group, class, custom_details",
				Returns:     "JSON with status, message, and dedup_key",
			},
		},
	}
}

func getK8sSchema() ToolTypeSchema {
	return ToolTypeSchema{
		Name:        "kubernetes",
		Description: "Read-only Kubernetes cluster diagnostics. Query pods, nodes, deployments, services, events, and logs for incident investigation without making any mutations.",
		Version:     "1.0.0",
		SettingsSchema: SettingsSchema{
			Type:     "object",
			Required: []string{"k8s_url", "k8s_token"},
			Properties: map[string]PropertySchema{
				"k8s_url": {
					Type:        "string",
					Description: "Kubernetes API server URL (e.g. https://k8s.example.com:6443)",
				},
				"k8s_token": {
					Type:        "string",
					Description: "Kubernetes Bearer token for authentication (service account token)",
					Secret:      true,
				},
				"k8s_ca_cert": {
					Type:        "string",
					Description: "PEM-encoded CA certificate for the Kubernetes API server",
					Format:      "textarea",
					Advanced:    true,
				},
				"k8s_verify_ssl": {
					Type:        "boolean",
					Description: "Verify SSL certificates when connecting to the Kubernetes API",
					Default:     true,
					Advanced:    true,
				},
				"k8s_timeout": {
					Type:        "integer",
					Description: "API request timeout in seconds",
					Default:     30,
					Minimum:     intPtr(5),
					Maximum:     intPtr(300),
					Advanced:    true,
				},
			},
		},
		Functions: []ToolFunction{
			// Namespaces
			{
				Name:        "get_namespaces",
				Description: "List all namespaces in the cluster",
				Parameters:  "label_selector, field_selector, limit",
				Returns:     "Kubernetes NamespaceList object with items array",
			},
			// Pods
			{
				Name:        "get_pods",
				Description: "List pods in a namespace with optional filters. When 'name' is provided, returns the single pod detail instead of a list.",
				Parameters:  "namespace (required), name, label_selector, field_selector, limit",
				Returns:     "Kubernetes PodList object with items array, or a single pod detail object when name is provided",
			},
			{
				Name:        "get_pod_detail",
				Description: "Get detailed information about a specific pod including status, containers, and conditions",
				Parameters:  "namespace (required), name (required)",
				Returns:     "JSON pod object with full details",
			},
			{
				Name:        "get_pod_logs",
				Description: "Get logs from a pod's container",
				Parameters:  "namespace (required), name (required), container, tail_lines (default 100), since_seconds, previous",
				Returns:     "Plain text log output",
			},
			// Events
			{
				Name:        "get_events",
				Description: "List events in a namespace (warnings, errors, scheduling events)",
				Parameters:  "namespace (required), label_selector, field_selector, limit",
				Returns:     "Kubernetes EventList object with items array",
			},
			// Deployments
			{
				Name:        "get_deployments",
				Description: "List deployments in a namespace with optional filters. When 'name' is provided, returns the single deployment detail instead of a list.",
				Parameters:  "namespace (required), name, label_selector, field_selector, limit",
				Returns:     "Kubernetes DeploymentList object with items array, or a single deployment detail object when name is provided",
			},
			{
				Name:        "get_deployment_detail",
				Description: "Get detailed information about a specific deployment including replicas, conditions, and strategy",
				Parameters:  "namespace (required), name (required)",
				Returns:     "JSON deployment object with full details",
			},
			// StatefulSets
			{
				Name:        "get_statefulsets",
				Description: "List statefulsets in a namespace with optional filters",
				Parameters:  "namespace (required), label_selector, field_selector, limit",
				Returns:     "Kubernetes StatefulSetList object with items array",
			},
			// DaemonSets
			{
				Name:        "get_daemonsets",
				Description: "List daemonsets in a namespace with optional filters",
				Parameters:  "namespace (required), label_selector, field_selector, limit",
				Returns:     "Kubernetes DaemonSetList object with items array",
			},
			// Jobs
			{
				Name:        "get_jobs",
				Description: "List jobs in a namespace with optional filters",
				Parameters:  "namespace (required), label_selector, field_selector, limit",
				Returns:     "Kubernetes JobList object with items array",
			},
			// CronJobs
			{
				Name:        "get_cronjobs",
				Description: "List cronjobs in a namespace with optional filters",
				Parameters:  "namespace (required), label_selector, field_selector, limit",
				Returns:     "Kubernetes CronJobList object with items array",
			},
			// Nodes
			{
				Name:        "get_nodes",
				Description: "List nodes with conditions and allocatable resources",
				Parameters:  "label_selector, field_selector, limit",
				Returns:     "Kubernetes NodeList object with items array",
			},
			{
				Name:        "get_node_detail",
				Description: "Get detailed information about a specific node including conditions, capacity, and taints",
				Parameters:  "name (required)",
				Returns:     "JSON node object with full details",
			},
			// Services
			{
				Name:        "get_services",
				Description: "List services in a namespace",
				Parameters:  "namespace (required), label_selector, field_selector, limit",
				Returns:     "Kubernetes ServiceList object with items array",
			},
			// ConfigMaps
			{
				Name:        "get_configmaps",
				Description: "List configmaps in a namespace (names and metadata only, not data contents)",
				Parameters:  "namespace (required), label_selector, field_selector, limit",
				Returns:     "Kubernetes ConfigMapList object with items array (data/binaryData fields stripped)",
			},
			// Ingresses
			{
				Name:        "get_ingresses",
				Description: "List ingresses in a namespace",
				Parameters:  "namespace (required), label_selector, field_selector, limit",
				Returns:     "Kubernetes IngressList object with items array",
			},
			// Generic
			{
				Name:        "api_request",
				Description: "Generic read-only GET request to any Kubernetes API endpoint",
				Parameters:  "path (required, must start with /api or /apis), params (optional query parameters)",
				Returns:     "JSON response from the Kubernetes API",
			},
		},
	}
}

func getNetBoxSchema() ToolTypeSchema {
	return ToolTypeSchema{
		Name:        "netbox",
		Description: "NetBox CMDB integration. Read-only access to DCIM (devices, sites, racks, interfaces, cables), IPAM (IPs, prefixes, VLANs, VRFs), Circuits, Virtualization (VMs, clusters), and Tenancy data for infrastructure context during incident investigation.",
		Version:     "1.0.0",
		SettingsSchema: SettingsSchema{
			Type:     "object",
			Required: []string{"netbox_url", "netbox_api_token"},
			Properties: map[string]PropertySchema{
				"netbox_url": {
					Type:        "string",
					Description: "NetBox instance URL (e.g. https://netbox.example.com)",
				},
				"netbox_api_token": {
					Type:        "string",
					Description: "NetBox API token for authentication",
					Secret:      true,
				},
				"netbox_verify_ssl": {
					Type:        "boolean",
					Description: "Verify SSL certificates",
					Default:     true,
					Advanced:    true,
				},
				"netbox_timeout": {
					Type:        "integer",
					Description: "API request timeout in seconds",
					Default:     30,
					Minimum:     intPtr(5),
					Maximum:     intPtr(300),
					Advanced:    true,
				},
			},
		},
		Functions: []ToolFunction{
			// DCIM
			{
				Name:        "get_devices",
				Description: "List/search devices with filters",
				Parameters:  "name, site, role, status, tag, platform, tenant, q, limit, offset",
				Returns:     "JSON array of device objects",
			},
			{
				Name:        "get_device",
				Description: "Get device details by ID",
				Parameters:  "id (required)",
				Returns:     "JSON device object with full details",
			},
			{
				Name:        "get_interfaces",
				Description: "List device interfaces with filters",
				Parameters:  "device, device_id, name, type, enabled, limit, offset",
				Returns:     "JSON array of interface objects",
			},
			{
				Name:        "get_sites",
				Description: "List sites with filters",
				Parameters:  "name, region, status, tag, tenant, q, limit, offset",
				Returns:     "JSON array of site objects",
			},
			{
				Name:        "get_racks",
				Description: "List racks with filters",
				Parameters:  "site, name, status, role, tenant, q, limit, offset",
				Returns:     "JSON array of rack objects",
			},
			{
				Name:        "get_cables",
				Description: "List cable connections with filters",
				Parameters:  "device, site, type, status, limit, offset",
				Returns:     "JSON array of cable objects",
			},
			{
				Name:        "get_device_types",
				Description: "List device types/models with filters",
				Parameters:  "manufacturer, model, q, limit, offset",
				Returns:     "JSON array of device type objects",
			},
			// IPAM
			{
				Name:        "get_ip_addresses",
				Description: "List/search IP addresses with filters",
				Parameters:  "address, device, interface, vrf, tenant, status, q, limit, offset",
				Returns:     "JSON array of IP address objects",
			},
			{
				Name:        "get_prefixes",
				Description: "List IP prefixes/subnets with filters",
				Parameters:  "prefix, site, vrf, vlan, tenant, status, q, limit, offset",
				Returns:     "JSON array of prefix objects",
			},
			{
				Name:        "get_vlans",
				Description: "List VLANs with filters",
				Parameters:  "vid, name, site, group, tenant, q, limit, offset",
				Returns:     "JSON array of VLAN objects",
			},
			{
				Name:        "get_vrfs",
				Description: "List VRFs with filters",
				Parameters:  "name, tenant, q, limit, offset",
				Returns:     "JSON array of VRF objects",
			},
			// Circuits
			{
				Name:        "get_circuits",
				Description: "List circuits with filters",
				Parameters:  "provider, type, status, tenant, q, limit, offset",
				Returns:     "JSON array of circuit objects",
			},
			{
				Name:        "get_providers",
				Description: "List circuit providers with filters",
				Parameters:  "name, q, limit, offset",
				Returns:     "JSON array of provider objects",
			},
			// Virtualization
			{
				Name:        "get_virtual_machines",
				Description: "List virtual machines with filters",
				Parameters:  "name, cluster, site, status, role, tenant, q, limit, offset",
				Returns:     "JSON array of virtual machine objects",
			},
			{
				Name:        "get_clusters",
				Description: "List clusters with filters",
				Parameters:  "name, type, group, site, tenant, q, limit, offset",
				Returns:     "JSON array of cluster objects",
			},
			{
				Name:        "get_vm_interfaces",
				Description: "List VM interfaces with filters",
				Parameters:  "virtual_machine, name, enabled, limit, offset",
				Returns:     "JSON array of VM interface objects",
			},
			// Tenancy
			{
				Name:        "get_tenants",
				Description: "List tenants with filters",
				Parameters:  "name, group, q, limit, offset",
				Returns:     "JSON array of tenant objects",
			},
			{
				Name:        "get_tenant_groups",
				Description: "List tenant groups with filters",
				Parameters:  "name, q, limit, offset",
				Returns:     "JSON array of tenant group objects",
			},
			// Generic
			{
				Name:        "api_request",
				Description: "Generic read-only API request to any NetBox endpoint",
				Parameters:  "path (required), query_params, limit, offset",
				Returns:     "JSON response from the NetBox API",
			},
		},
	}
}

func getJiraSchema() ToolTypeSchema {
	return ToolTypeSchema{
		Name:        "jira",
		Description: "Jira issue tracker integration. Supports both Atlassian Cloud (REST API v3) and self-hosted Jira Server / Data Center (REST API v2). Read methods (search, issue detail, comments, transitions, changelog, projects, users) are always available; write methods (add_comment, transition_issue, create_issue, update_issue) require jira_allow_writes=true.",
		Version:     "1.0.0",
		SettingsSchema: SettingsSchema{
			Type:     "object",
			Required: []string{"jira_url", "jira_auth_type", "jira_api_token"},
			Properties: map[string]PropertySchema{
				"jira_url": {
					Type:        "string",
					Description: "Jira base URL (e.g. https://your-org.atlassian.net for Cloud, or https://jira.example.com for self-hosted)",
					Example:     "https://your-org.atlassian.net",
				},
				"jira_auth_type": {
					Type:        "string",
					Description: "Authentication scheme. Use 'cloud_basic' for Atlassian Cloud (email + API token), 'server_bearer' for self-hosted Personal Access Tokens, or 'basic' for generic username + password/token Basic auth.",
					Enum:        []string{"cloud_basic", "server_bearer", "basic"},
					Default:     "cloud_basic",
				},
				"jira_username": {
					Type:        "string",
					Description: "Username or email (required for cloud_basic and basic auth). For Atlassian Cloud this is the account email.",
				},
				"jira_api_token": {
					Type:        "string",
					Description: "API token. For Atlassian Cloud, generate at id.atlassian.com. For self-hosted Jira Server/DC use a Personal Access Token (server_bearer) or password (basic).",
					Secret:      true,
				},
				"jira_api_version": {
					Type:        "string",
					Description: "Jira REST API version. Use '3' for Atlassian Cloud (default), '2' for self-hosted Jira Server / Data Center.",
					Enum:        []string{"2", "3"},
					Default:     "3",
				},
				"jira_allow_writes": {
					Type:        "boolean",
					Description: "Allow write operations (add_comment, transition_issue, create_issue, update_issue). Disabled by default for safety.",
					Default:     false,
					Warning:     "Enabling this allows the agent to add comments, transition issues, and create/update issues in this Jira instance.",
				},
				"jira_verify_ssl": {
					Type:        "boolean",
					Description: "Verify SSL certificates",
					Default:     true,
					Advanced:    true,
				},
				"jira_timeout": {
					Type:        "integer",
					Description: "API request timeout in seconds",
					Default:     30,
					Minimum:     intPtr(5),
					Maximum:     intPtr(300),
					Advanced:    true,
				},
			},
		},
		Functions: []ToolFunction{
			// Read-only
			{
				Name:        "search_issues",
				Description: "Search issues with a JQL query. Supports paging via start_at / max_results.",
				Parameters:  "jql (required), fields, expand, start_at, max_results",
				Returns:     "JSON object with issues array and paging metadata",
			},
			{
				Name:        "get_issue",
				Description: "Get a single issue by key or ID",
				Parameters:  "key (required), expand, fields",
				Returns:     "JSON issue object with full details",
			},
			{
				Name:        "get_issue_comments",
				Description: "Get comments for an issue",
				Parameters:  "key (required), start_at, max_results",
				Returns:     "JSON object with comments array and paging metadata",
			},
			{
				Name:        "get_issue_transitions",
				Description: "List available workflow transitions for an issue",
				Parameters:  "key (required)",
				Returns:     "JSON object with transitions array",
			},
			{
				Name:        "get_issue_changelog",
				Description: "Get the changelog (history of field changes) for an issue",
				Parameters:  "key (required), start_at, max_results",
				Returns:     "JSON object with changelog histories array",
			},
			{
				Name:        "get_projects",
				Description: "Search and list Jira projects",
				Parameters:  "query, start_at, max_results",
				Returns:     "JSON object with project values array",
			},
			{
				Name:        "get_project",
				Description: "Get a single Jira project by key or ID",
				Parameters:  "key (required)",
				Returns:     "JSON project object with full details",
			},
			{
				Name:        "search_users",
				Description: "Search Jira users by query",
				Parameters:  "query (required), start_at, max_results",
				Returns:     "JSON array of user objects",
			},
			{
				Name:        "api_request",
				Description: "Generic read-only GET request to any Jira REST endpoint (path must start with /rest/)",
				Parameters:  "path (required), params (optional query parameters)",
				Returns:     "JSON response from the Jira API",
			},
			// Write (requires jira_allow_writes=true)
			{
				Name:        "add_comment",
				Description: "Add a comment to an issue. Requires jira_allow_writes=true on the instance.",
				Parameters:  "key (required), body (required)",
				Returns:     "JSON comment object",
			},
			{
				Name:        "transition_issue",
				Description: "Move an issue through a workflow transition. Requires jira_allow_writes=true on the instance.",
				Parameters:  "key (required), transition_id (required), comment, fields",
				Returns:     "JSON status object",
			},
			{
				Name:        "create_issue",
				Description: "Create a new issue. Requires jira_allow_writes=true on the instance.",
				Parameters:  "project_key (required), issue_type (required), summary (required), description, assignee, priority, labels, fields",
				Returns:     "JSON created issue object (id, key, self)",
			},
			{
				Name:        "update_issue",
				Description: "Update fields on an existing issue. Requires jira_allow_writes=true on the instance.",
				Parameters:  "key (required), fields (required)",
				Returns:     "JSON status object",
			},
		},
	}
}

func getGiteaSchema() ToolTypeSchema {
	return ToolTypeSchema{
		Name:        "gitea",
		Description: "Gitea (and Forgejo) pull requests for pre-merge review: read a pull request, its changed files, commits, diffs (per file, with a byte budget), comments and reviews, and repository files at any ref. Commenting is off unless gitea_allow_comments=true; merging is off unless gitea_merge_targets lists the repository and base branch.",
		Version:     "1.0.0",
		SettingsSchema: SettingsSchema{
			Type:     "object",
			Required: []string{"gitea_url", "gitea_token"},
			Properties: map[string]PropertySchema{
				"gitea_url": {
					Type:        "string",
					Description: "Gitea base URL (without /api/v1)",
					Example:     "https://git.example.com",
				},
				"gitea_token": {
					Type:        "string",
					Description: "Gitea access token. Read-only scopes are enough: read:repository (and read:issue for comments); add write:issue only to allow comments, and write:repository plus read:user only to allow merges (the merge checks the token user).",
					Secret:      true,
				},
				"gitea_allowed_repos": {
					Type:        "string",
					Description: "Repositories the agent may read, one per line as owner/repo or owner/* (# starts a comment). Empty = every repository the token can read.",
					Format:      "textarea",
					Example:     "infra/puppet\ninfra/*",
				},
				"gitea_allow_comments": {
					Type:        "boolean",
					Description: "Allow gitea.create_pull_request_comment. Disabled by default.",
					Default:     false,
					Warning:     "Enabling this lets the agent post comments on pull requests with this token.",
				},
				"gitea_merge_targets": {
					Type: "string",
					Description: "Where gitea.merge_pull_request may merge, one per line: owner/repo:branch, then optional path globs " +
						"(a changed file must match one plain glob, if any, and no !glob; ** crosses directories). Empty = merging disabled. " +
						"The token needs write access, and the pull request author must not be the token user.",
					Format:  "textarea",
					Example: "ops/prometheus-rules:test rules/**/*.rule\ninfra/puppet:preprod !.gocd.yaml !Puppetfile",
					Warning: "Every line lets the agent merge into that branch with this token. A branch that deploys on merge is a production change.",
				},
				"gitea_merge_max_files": {
					Type:        "integer",
					Description: "A merge is refused when the pull request changes more files than this",
					Default:     10, // gitea.DefaultMergeMaxFiles
					Minimum:     intPtr(1),
					Advanced:    true,
				},
				"gitea_merge_max_lines": {
					Type:        "integer",
					Description: "A merge is refused when the pull request adds plus deletes more lines than this",
					Default:     300, // gitea.DefaultMergeMaxLines
					Minimum:     intPtr(1),
					Advanced:    true,
				},
				"gitea_verify_ssl": {
					Type:        "boolean",
					Description: "Verify SSL certificates",
					Default:     true,
					Advanced:    true,
				},
				"gitea_timeout": {
					Type:        "integer",
					Description: "API request timeout in seconds",
					Default:     30,
					Minimum:     intPtr(5),
					Maximum:     intPtr(300),
					Advanced:    true,
				},
			},
		},
		Functions: []ToolFunction{
			{Name: "get_pull_request", Description: "Pull request metadata", Parameters: "repo + number, or pr_url", Returns: "JSON: title, body, author, base/head, state, mergeable, labels"},
			{Name: "list_pull_request_files", Description: "Changed files with status and line counts", Parameters: "repo + number, or pr_url", Returns: "JSON: files array"},
			{Name: "list_pull_request_commits", Description: "Commits with author, committer and first message line; committer_differs marks a committer who is not the author", Parameters: "repo + number, or pr_url; include_files (file names per commit, capped)", Returns: "JSON: commits array"},
			{Name: "get_pull_request_diff", Description: "Unified diff of one file or all files, cut at max_bytes", Parameters: "repo + number, or pr_url; file, max_bytes", Returns: "diff text with a [TRUNCATED] marker when cut"},
			{Name: "get_file", Description: "A file at a branch, tag or commit", Parameters: "repo (required), path (required), ref, max_bytes", Returns: "file text"},
			{Name: "list_pull_request_comments", Description: "Conversation comments and reviews with inline comments", Parameters: "repo + number, or pr_url", Returns: "JSON: comments, reviews"},
			{Name: "search_pull_requests", Description: "List pull requests of a repository", Parameters: "repo (required), state, query, labels, author, limit, page", Returns: "JSON: pull_requests array"},
			{Name: "create_pull_request_comment", Description: "Post a comment (write). Requires gitea_allow_comments=true.", Parameters: "repo + number, or pr_url; body (required)", Returns: "JSON: comment_id, html_url"},
			{Name: "merge_pull_request", Description: "Merge (write). Requires the repo and base branch in gitea_merge_targets; hard gates on head sha, paths, size, labels, author and reviews.", Parameters: "repo + number, or pr_url; head_sha (required, full sha), reason (required), style", Returns: "JSON: merged, merge_commit_sha, base, merged_head"},
		},
	}
}

// getGitRepoSchema describes a mirrored git repository. The API keeps the
// mirror (internal/services/git_repo_sync.go); the gateway registers no
// functions for it: agents read the files at /akmatori/repos/<logical_name>.
func getGitRepoSchema() ToolTypeSchema {
	return ToolTypeSchema{
		Name:        "git_repo",
		Description: "Read-only mirror of a git repository (device configs, runbooks, IaC). Akmatori clones it shallow and fetches it every git_sync_interval seconds; agents read it on disk at /akmatori/repos/<logical_name> with git and rg. No gateway functions.",
		Version:     "1.0.0",
		SettingsSchema: SettingsSchema{
			Type:     "object",
			Required: []string{"git_url"},
			Properties: map[string]PropertySchema{
				"git_url": {
					Type:        "string",
					Description: "Clone URL: https://host/owner/repo.git, ssh://git@host:port/owner/repo.git or git@host:owner/repo.git. No credentials in the URL.",
					Example:     "ssh://git@git.example.com:2222/netops/configs.git",
				},
				"git_branch": {
					Type:        "string",
					Description: "Branch to mirror. Empty = the remote's default branch.",
				},
				"git_auth": {
					Type:        "string",
					Description: "none (public repository), token (https) or ssh_key (ssh). Empty = picked from the fields you fill in.",
					Enum:        []string{"none", "token", "ssh_key"},
				},
				"git_token": {
					Type:        "string",
					Description: "Read-only access token for https (sent as HTTP basic auth, never stored in the mirror).",
					Secret:      true,
				},
				"git_username": {
					Type:        "string",
					Description: "User name for the token. GitHub: x-access-token; GitLab: oauth2 or any; Gitea/Forgejo: your user name. Default: git.",
					Advanced:    true,
				},
				"git_ssh_private_key": {
					Type:        "string",
					Description: "Private key (PEM/OpenSSH, no passphrase) of a read-only deploy key.",
					Secret:      true,
					Format:      "textarea",
				},
				"git_ssh_known_hosts": {
					Type:        "string",
					Description: "known_hosts lines for the git server (ssh-keyscan -p <port> <host>). Empty = trust the key seen on the first connect and pin it.",
					Format:      "textarea",
					Advanced:    true,
				},
				"git_history_days": {
					Type:        "integer",
					Description: "Days of history to keep (shallow clone, trimmed daily). 0 = newest commit only.",
					Default:     30,
					Minimum:     intPtr(0),
					Maximum:     intPtr(3650),
				},
				"git_sync_interval": {
					Type:        "integer",
					Description: "Seconds between fetches.",
					Default:     300,
					Minimum:     intPtr(60),
					Maximum:     intPtr(86400),
				},
				"git_max_size_mb": {
					Type:        "integer",
					Description: "The mirror is removed and not retried when it grows over this size (MB) until a setting changes.",
					Default:     2048,
					Minimum:     intPtr(1),
					Advanced:    true,
				},
			},
		},
		Functions: []ToolFunction{},
	}
}

func getGoogleDriveSchema() ToolTypeSchema {
	return ToolTypeSchema{
		Name:        "google_drive",
		Description: "Google Drive, Docs, Sheets and Slides through a Google service account: search files, read Docs/Slides as text and Sheets as CSV, read Sheets ranges, and append or update Sheets rows (writes are off unless gdrive_allow_writes=true). The service account sees only files shared with its email.",
		Version:     "1.0.0",
		SettingsSchema: SettingsSchema{
			Type:     "object",
			Required: []string{"gdrive_service_account_json"},
			Properties: map[string]PropertySchema{
				"gdrive_service_account_json": {
					Type:        "string",
					Description: "Service-account JSON key (Google Cloud → IAM → Service accounts → Keys → Add key → JSON). Enable the Google Drive API and Google Sheets API in its project, then share the files or folders with the service account's client_email.",
					Secret:      true,
					Format:      "textarea",
				},
				"gdrive_allow_writes": {
					Type:        "boolean",
					Description: "Allow sheets_append_rows and sheets_update_values. Disabled by default.",
					Default:     false,
					Warning:     "Enabling this lets the agent change every spreadsheet shared with the service account as Editor.",
				},
				"gdrive_impersonate_user": {
					Type:        "string",
					Description: "Google Workspace user to act as (domain-wide delegation). Empty = the service account itself.",
					Example:     "ops-bot@example.com",
					Advanced:    true,
				},
				"gdrive_timeout": {
					Type:        "integer",
					Description: "API request timeout in seconds",
					Default:     30,
					Minimum:     intPtr(5),
					Maximum:     intPtr(300),
					Advanced:    true,
				},
			},
		},
		Functions: []ToolFunction{
			{Name: "search_files", Description: "Search files shared with the service account", Parameters: "query, type, folder, limit, page_token", Returns: "JSON: files (id, name, type, owner, link), next_page_token"},
			{Name: "read_file", Description: "Docs/Slides as text, Sheets as CSV per tab, text files", Parameters: "file (required: id or link), max_bytes", Returns: "JSON: file metadata and content, truncated flag"},
			{Name: "sheets_get_values", Description: "List tabs, or read the values of a range", Parameters: "spreadsheet (required), range, max_rows", Returns: "JSON: tabs, or range and values"},
			{Name: "sheets_append_rows", Description: "Append rows to a table (write). Requires gdrive_allow_writes=true.", Parameters: "spreadsheet, range, rows (required); value_input", Returns: "JSON: updated_range, updated_rows"},
			{Name: "sheets_update_values", Description: "Overwrite a range (write). Requires gdrive_allow_writes=true.", Parameters: "spreadsheet, range, values (required); value_input", Returns: "JSON: updated_range, updated_cells"},
		},
	}
}

func getGitHubSchema() ToolTypeSchema {
	return ToolTypeSchema{
		Name:        "github",
		Description: "GitHub pull requests for pre-merge review (github.com, GHE.com or GitHub Enterprise Server): read a pull request, its changed files, diffs (per file, with a byte budget), comments, reviews and inline comments, and repository files at any ref. Commenting is off unless github_allow_comments=true.",
		Version:     "1.0.0",
		SettingsSchema: SettingsSchema{
			Type:     "object",
			Required: []string{"github_token"},
			Properties: map[string]PropertySchema{
				"github_url": {
					Type:        "string",
					Description: "GitHub URL: https://github.com (default), https://<name>.ghe.com, or your GitHub Enterprise Server URL (the API path /api/v3 is added)",
					Default:     "https://github.com",
					Example:     "https://github.example.com",
				},
				"github_token": {
					Type:        "string",
					Description: "GitHub personal access token. A fine-grained token with read-only Pull requests and Contents access is enough; add Pull requests: write only to allow comments. A classic token needs repo for private repositories.",
					Secret:      true,
				},
				"github_allowed_repos": {
					Type:        "string",
					Description: "Repositories the agent may read, one per line as owner/repo or owner/* (# starts a comment). Empty = every repository the token can read.",
					Format:      "textarea",
					Example:     "infra/terraform\ninfra/*",
				},
				"github_allow_comments": {
					Type:        "boolean",
					Description: "Allow github.create_pull_request_comment. Disabled by default.",
					Default:     false,
					Warning:     "Enabling this lets the agent post comments on pull requests with this token.",
				},
				"github_verify_ssl": {
					Type:        "boolean",
					Description: "Verify SSL certificates",
					Default:     true,
					Advanced:    true,
				},
				"github_timeout": {
					Type:        "integer",
					Description: "API request timeout in seconds",
					Default:     30,
					Minimum:     intPtr(5),
					Maximum:     intPtr(300),
					Advanced:    true,
				},
			},
		},
		Functions: []ToolFunction{
			{Name: "get_pull_request", Description: "Pull request metadata", Parameters: "repo + number, or pr_url", Returns: "JSON: title, body, author, base/head, state, mergeable, labels, line counts"},
			{Name: "list_pull_request_files", Description: "Changed files with status and line counts", Parameters: "repo + number, or pr_url", Returns: "JSON: files array"},
			{Name: "get_pull_request_diff", Description: "Unified diff of one file or all files, cut at max_bytes", Parameters: "repo + number, or pr_url; file, max_bytes", Returns: "diff text with a [TRUNCATED] marker when cut"},
			{Name: "get_file", Description: "A file (or a directory listing) at a branch, tag or commit", Parameters: "repo (required), path (required), ref, max_bytes", Returns: "file text"},
			{Name: "list_pull_request_comments", Description: "Conversation comments, reviews and inline comments", Parameters: "repo + number, or pr_url", Returns: "JSON: comments, reviews"},
			{Name: "search_pull_requests", Description: "Search pull requests of a repository", Parameters: "repo (required), state, query, labels, author, limit, page", Returns: "JSON: pull_requests array, total_count"},
			{Name: "create_pull_request_comment", Description: "Post a comment (write). Requires github_allow_comments=true.", Parameters: "repo + number, or pr_url; body (required)", Returns: "JSON: comment_id, html_url"},
		},
	}
}
