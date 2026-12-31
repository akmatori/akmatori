package services

import (
	"bytes"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/akmatori/akmatori/internal/database"
)

var connectorWriteMethods = map[string][]string{
	"grafana":    {"silence_alert", "create_annotation"},
	"pagerduty":  {"acknowledge_incident", "resolve_incident", "reassign_incident", "add_incident_note", "send_event"},
	"catchpoint": {"acknowledge_alerts", "run_instant_test"},
}

func TestGenerateToolUsageExample_WriteSwitch(t *testing.T) {
	for toolType, methods := range connectorWriteMethods {
		setting := toolType + "_allow_writes"
		for state, settings := range map[string]database.JSONB{
			"no settings": nil,
			"missing":     {},
			"off":         {setting: false},
			"text":        {setting: "true"},
			"on":          {setting: true},
		} {
			t.Run(toolType+"/"+state, func(t *testing.T) {
				example := generateToolUsageExample(database.ToolInstance{
					Name: "Prod", LogicalName: "prod", Settings: settings,
					ToolType: database.ToolType{Name: toolType},
				})
				if strings.Contains(example, "%!") {
					t.Errorf("fmt error marker in: %s", example)
				}
				if strings.Contains(example, "confirming intent") {
					t.Error("the old rule is still there")
				}
				if !strings.Contains(example, "`"+setting+"`") {
					t.Errorf("the rule must name %s: %s", setting, example)
				}
				if !strings.Contains(example, `gateway_call("`+toolType+`.get_`) {
					t.Errorf("examples of reading calls are missing: %s", example)
				}
				on := state == "on"
				if got := strings.Contains(example, "do not call them"); got == on {
					t.Errorf("says \"do not call them\" = %v with the switch %s", got, state)
				}
				if got := strings.Contains(example, "The operator turned them on"); got != on {
					t.Errorf("says \"The operator turned them on\" = %v with the switch %s", got, state)
				}
				calls := 0
				for _, m := range methods {
					if !strings.Contains(example, "`"+m+"` **(write)**") {
						t.Errorf("%s is not marked as a write method", m)
					}
					calls += strings.Count(example, `gateway_call("`+toolType+"."+m+`"`)
				}
				// Grafana has never had an example of a write call.
				if want := on && toolType != "grafana"; (calls > 0) != want {
					t.Errorf("%d examples of write calls with the switch %s", calls, state)
				}
			})
		}
	}
}

func TestWarnConnectorWritesOff(t *testing.T) {
	db := setupSkillTestDB(t)
	var log bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	add := func(toolType, name string, settings database.JSONB) {
		t.Helper()
		tt := database.ToolType{Name: toolType}
		if err := db.Where("name = ?", toolType).FirstOrCreate(&tt).Error; err != nil {
			t.Fatal(err)
		}
		ti := database.ToolInstance{ToolTypeID: tt.ID, Name: name, LogicalName: name, Settings: settings, Enabled: true}
		if err := db.Create(&ti).Error; err != nil {
			t.Fatal(err)
		}
	}

	// Nothing to warn about: the switch is on, or the type has no such switch.
	add("grafana", "grafana-on", database.JSONB{"grafana_allow_writes": true})
	add("pagerduty", "pagerduty-on", database.JSONB{"pagerduty_allow_writes": true})
	add("catchpoint", "catchpoint-on", database.JSONB{"catchpoint_allow_writes": true})
	add("jira", "jira-off", database.JSONB{"jira_allow_writes": false})
	add("zabbix", "zabbix", nil)
	if off := WarnConnectorWritesOff(db); len(off) != 0 || log.Len() != 0 {
		t.Fatalf("expected no warning, got %v, log: %s", off, log.String())
	}

	add("grafana", "grafana-missing", database.JSONB{"grafana_url": "https://grafana.example.com"})
	add("pagerduty", "pagerduty-off", database.JSONB{"pagerduty_allow_writes": false})
	add("catchpoint", "catchpoint-null", nil)
	add("grafana", "grafana-disabled", nil)
	if err := db.Model(&database.ToolInstance{}).Where("name = ?", "grafana-disabled").Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}

	want := []string{"grafana-missing (grafana)", "pagerduty-off (pagerduty)", "catchpoint-null (catchpoint)"}
	if off := WarnConnectorWritesOff(db); !reflect.DeepEqual(off, want) {
		t.Errorf("connectors = %v, want %v", off, want)
	}
	if got := strings.Count(log.String(), "level=WARN"); got != 1 {
		t.Errorf("expected one warning, got %d: %s", got, log.String())
	}
	for _, name := range want {
		if !strings.Contains(log.String(), name) {
			t.Errorf("the warning must name %s: %s", name, log.String())
		}
	}
	for _, name := range []string{"-on", "jira-off", "zabbix", "grafana-disabled"} {
		if strings.Contains(log.String(), name) {
			t.Errorf("the warning must not name %s: %s", name, log.String())
		}
	}
}
