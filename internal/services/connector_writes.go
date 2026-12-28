package services

import (
	"fmt"
	"log/slog"
	"strings"

	"github.com/akmatori/akmatori/internal/database"
	"gorm.io/gorm"
)

// connectorWriteSwitches names, per tool type, the setting that turns on its
// write methods. The gateway enforces it (verifyWriteGate in the tool's
// package); here it only decides what the agent and the operator are told.
var connectorWriteSwitches = map[string]string{
	"catchpoint": "catchpoint_allow_writes",
	"grafana":    "grafana_allow_writes",
	"pagerduty":  "pagerduty_allow_writes",
}

// connectorWritesAllowed reports whether the operator turned on the write
// methods of a connector. A missing setting means off, like in the gateway.
func connectorWritesAllowed(tool database.ToolInstance) bool {
	allowed, _ := tool.Settings[connectorWriteSwitches[tool.ToolType.Name]].(bool)
	return allowed
}

// writeMethodsRule tells the agent what **(write)** means for this connector.
func writeMethodsRule(tool database.ToolInstance) string {
	setting := connectorWriteSwitches[tool.ToolType.Name]
	if connectorWritesAllowed(tool) {
		return fmt.Sprintf("**(write)** marks methods that mutate state. The operator turned them on for this connector (`%s`) and nobody is asked before a call takes effect: call one only when your task, a skill or a runbook asks for it.", setting)
	}
	return fmt.Sprintf("**(write)** marks methods that mutate state. They are off for this connector (`%s`) and the gateway refuses them: do not call them, put the action you suggest into your report instead.", setting)
}

// WarnConnectorWritesOff logs one warning that names the enabled Grafana,
// PagerDuty and Catchpoint connectors whose write methods are off, so that an
// operator whose skill or cron job uses them finds the reason after an upgrade.
func WarnConnectorWritesOff(db *gorm.DB) []string {
	var instances []database.ToolInstance
	if err := db.Preload("ToolType").Where("enabled = ?", true).Order("id ASC").Find(&instances).Error; err != nil {
		slog.Warn("could not check which connectors have write operations off", "err", err)
		return nil
	}
	var off []string
	for _, ti := range instances {
		if _, ok := connectorWriteSwitches[ti.ToolType.Name]; ok && !connectorWritesAllowed(ti) {
			off = append(off, fmt.Sprintf("%s (%s)", ti.Name, ti.ToolType.Name))
		}
	}
	if len(off) > 0 {
		slog.Warn("write operations are off for these connectors: the agent can read from them, but calls that change something are refused. If a skill or cron job needs such calls, turn on \"Allow write operations\" in the connector",
			"count", len(off), "connectors", strings.Join(off, "; "))
	}
	return off
}
