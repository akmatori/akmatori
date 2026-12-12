package auth

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"

	"github.com/akmatori/mcp-gateway/internal/database"
	"gorm.io/gorm"
)

// runStatusRunning is the only agent run state that gets tools.
const runStatusRunning = "running"

// RunAllowlists resolves the tool allowlist of an agent run from the
// agent_runs row that the API wrote before it dispatched the run. The caller's
// X-Tool-Allowlist header is not trusted: the run id selects the allowlist,
// and the API alone writes it.
//
// Every lookup fails closed: a missing run id or scope, an unknown run, a run
// of another scope, a run that ended, or a row with no stored allowlist all
// give a non-nil empty allowlist (reject all). The row is read on every
// request (one lookup on the unique run_id index), so a run loses its tools as
// soon as it ends.
type RunAllowlists struct {
	db *gorm.DB
}

// NewRunAllowlists returns a resolver that reads agent_runs from db.
func NewRunAllowlists(db *gorm.DB) *RunAllowlists {
	return &RunAllowlists{db: db}
}

// RunAllowlist returns the allowlist of runID when it is a running run of
// scopeID. It never returns nil.
func (r *RunAllowlists) RunAllowlist(ctx context.Context, runID, scopeID string) []AllowlistEntry {
	none := []AllowlistEntry{}
	if r == nil || r.db == nil || runID == "" || scopeID == "" {
		return none
	}

	var run database.AgentRun
	err := r.db.WithContext(ctx).Select("run_id", "scope_uuid", "status", "completed_at", "tool_allowlist").
		Where("run_id = ?", runID).Take(&run).Error
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			slog.Error("run allowlist lookup failed; the request gets no tools", "run_id", runID, "err", err)
		}
		return none
	}
	// completed_at is set when the worker reports the end of the run. The
	// status can stay "running" after that, until the answer is stored.
	if run.ScopeUUID != scopeID || run.Status != runStatusRunning || run.CompletedAt != nil {
		return none
	}
	if run.ToolAllowlist == "" {
		slog.Warn("run has no stored tool allowlist; the request gets no tools", "run_id", runID)
		return none
	}
	var entries []AllowlistEntry
	if err := json.Unmarshal([]byte(run.ToolAllowlist), &entries); err != nil || entries == nil {
		slog.Warn("run has an invalid tool allowlist; the request gets no tools", "run_id", runID, "err", err)
		return none
	}
	return entries
}
