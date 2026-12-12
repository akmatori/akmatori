package auth

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/akmatori/mcp-gateway/internal/database"
	"gorm.io/gorm"
)

// finishedRunStatuses are agent run states that no longer get tools.
var finishedRunStatuses = map[string]bool{"completed": true, "failed": true, "superseded": true}

// RunAllowlists resolves the tool allowlist of an agent run from the
// agent_runs row that the API wrote before it dispatched the run. The caller's
// X-Tool-Allowlist header is not trusted: the run id selects the allowlist,
// and the API alone writes it.
//
// Every lookup fails closed: a missing run id or scope, an unknown run, a run
// of another scope, a finished run, or a row with no stored allowlist all give
// a non-nil empty allowlist (reject all).
type RunAllowlists struct {
	db  *gorm.DB
	ttl time.Duration
	now func() time.Time

	mu    sync.Mutex
	cache map[string]cachedRunAllowlist
}

type cachedRunAllowlist struct {
	scopeID string
	entries []AllowlistEntry
	expires time.Time
}

// NewRunAllowlists returns a resolver that caches a running run's allowlist
// for ttl. A run that finishes keeps its tools for at most ttl.
func NewRunAllowlists(db *gorm.DB, ttl time.Duration) *RunAllowlists {
	return &RunAllowlists{db: db, ttl: ttl, now: time.Now, cache: make(map[string]cachedRunAllowlist)}
}

// RunAllowlist returns the allowlist of runID when it is a running run of
// scopeID. It never returns nil.
func (r *RunAllowlists) RunAllowlist(ctx context.Context, runID, scopeID string) []AllowlistEntry {
	if r == nil || r.db == nil || runID == "" || scopeID == "" {
		return []AllowlistEntry{}
	}
	now := r.now()

	r.mu.Lock()
	if c, ok := r.cache[runID]; ok {
		if now.Before(c.expires) {
			r.mu.Unlock()
			if c.scopeID != scopeID {
				return []AllowlistEntry{}
			}
			return copyEntries(c.entries)
		}
		delete(r.cache, runID)
	}
	r.mu.Unlock()

	var run database.AgentRun
	err := r.db.WithContext(ctx).Select("run_id", "scope_uuid", "status", "tool_allowlist").
		Where("run_id = ?", runID).Take(&run).Error
	if err != nil || finishedRunStatuses[run.Status] || run.ToolAllowlist == "" {
		return []AllowlistEntry{}
	}
	var entries []AllowlistEntry
	if err := json.Unmarshal([]byte(run.ToolAllowlist), &entries); err != nil || entries == nil {
		return []AllowlistEntry{}
	}

	r.mu.Lock()
	r.cache[runID] = cachedRunAllowlist{scopeID: run.ScopeUUID, entries: entries, expires: now.Add(r.ttl)}
	for id, c := range r.cache {
		if !now.Before(c.expires) {
			delete(r.cache, id)
		}
	}
	r.mu.Unlock()

	if run.ScopeUUID != scopeID {
		return []AllowlistEntry{}
	}
	return copyEntries(entries)
}

func copyEntries(entries []AllowlistEntry) []AllowlistEntry {
	out := make([]AllowlistEntry, len(entries))
	copy(out, entries)
	return out
}
