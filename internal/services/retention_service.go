package services

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/akmatori/akmatori/internal/database"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// RetentionService handles automatic cleanup of old incident data.
type RetentionService struct {
	dataDir string
	db      *gorm.DB
}

// NewRetentionService creates a new retention service.
// dataDir is the incidents directory (e.g., /akmatori/incidents).
func NewRetentionService(dataDir string, db *gorm.DB) *RetentionService {
	return &RetentionService{
		dataDir: dataDir,
		db:      db,
	}
}

// CleanupResult holds statistics from a cleanup run.
type CleanupResult struct {
	ExpiredIncidentsDeleted int
	ExpiredAlertsDeleted    int
	ExpiredEventsDeleted    int
	ExpiredRequestsCleared  int
	ExpiredDirsDeleted      int
	ExpiredBytesFreed       int64
	OrphanedDirsDeleted     int
	OrphanedBytesFreed      int64
	Errors                  []error
}

// RunCleanup executes both cleanup phases: expired incidents and orphaned directories.
func (s *RetentionService) RunCleanup() (*CleanupResult, error) {
	settings, err := s.getRetentionSettings()
	if err != nil {
		return nil, fmt.Errorf("failed to get retention settings: %w", err)
	}

	if !settings.Enabled {
		slog.Info("retention cleanup skipped: disabled")
		return &CleanupResult{}, nil
	}

	result := &CleanupResult{}

	// Phase 1: Delete expired incidents
	s.cleanupExpiredIncidents(settings.RetentionDays, result)

	// Phase 1a: Clear the work of expired request runs (cron ticks, Slack
	// and API requests, proposal chats). Run rows stay for statistics.
	s.cleanupExpiredRequests(settings.RetentionDays, result)

	// Phase 1b: Delete expired events (after incidents, so events of
	// incidents deleted above are no longer protected)
	s.cleanupExpiredEvents(settings.RetentionDays, result)

	// Phase 2: Delete orphaned directories
	s.cleanupOrphanedDirectories(result)

	logAttrs := []any{
		"expired_incidents_deleted", result.ExpiredIncidentsDeleted,
		"expired_alerts_deleted", result.ExpiredAlertsDeleted,
		"expired_events_deleted", result.ExpiredEventsDeleted,
		"expired_requests_cleared", result.ExpiredRequestsCleared,
		"expired_dirs_deleted", result.ExpiredDirsDeleted,
		"expired_bytes_freed", result.ExpiredBytesFreed,
		"orphaned_dirs_deleted", result.OrphanedDirsDeleted,
		"orphaned_bytes_freed", result.OrphanedBytesFreed,
		"errors", len(result.Errors),
	}
	if len(result.Errors) > 0 {
		slog.Warn("retention cleanup completed with errors", logAttrs...)
	} else {
		slog.Info("retention cleanup completed", logAttrs...)
	}

	return result, nil
}

// cleanupExpiredIncidents finds and removes incidents older than retentionDays.
func (s *RetentionService) cleanupExpiredIncidents(retentionDays int, result *CleanupResult) {
	cutoff := time.Now().AddDate(0, 0, -retentionDays)

	// Finished investigations expire by completion time; closed and merged
	// incidents (terminal, reached later) by the time they closed.
	var incidents []database.Incident
	err := s.db.Select("id, uuid, status, completed_at").
		Where("(status IN ? AND completed_at < ?) OR (status IN ? AND COALESCE(resolved_at, completed_at, updated_at) < ?)",
			[]database.IncidentStatus{database.IncidentStatusCompleted, database.IncidentStatusFailed, database.IncidentStatusDiagnosed},
			cutoff,
			[]database.IncidentStatus{database.IncidentStatusClosed, database.IncidentStatusMerged},
			cutoff,
		).Find(&incidents).Error
	if err != nil {
		result.Errors = append(result.Errors, fmt.Errorf("query expired incidents: %w", err))
		return
	}

	// Resolve dataDir once (with symlinks resolved) for path traversal checks.
	// If dataDir doesn't exist yet (e.g., fresh install), use the configured path
	// and continue — per-incident removeIncidentDir handles missing directories.
	absDataDir, err := filepath.EvalSymlinks(s.dataDir)
	if err != nil {
		if os.IsNotExist(err) {
			absDataDir = s.dataDir
		} else {
			result.Errors = append(result.Errors, fmt.Errorf("resolve data dir: %w", err))
			return
		}
	}

	for _, incident := range incidents {
		dirRemoved := s.removeScopeDir(incident.UUID, absDataDir, result)

		// Only delete the DB record if the directory was successfully removed (or didn't exist)
		if !dirRemoved {
			continue
		}

		// Delete linked alerts in the same transaction as the incident so a
		// deleted incident never leaves orphaned Alert rows behind (they'd be
		// unreachable by any resolve path — no incident left to close).
		var alertsDeleted int64
		if err := s.db.Transaction(func(tx *gorm.DB) error {
			del := tx.Where("incident_uuid = ?", incident.UUID).Delete(&database.Alert{})
			if del.Error != nil {
				return fmt.Errorf("delete linked alerts: %w", del.Error)
			}
			alertsDeleted = del.RowsAffected
			if err := clearRunWork(tx.Where("incident_uuid = ?", incident.UUID)); err != nil {
				return fmt.Errorf("clear run work: %w", err)
			}
			if err := noteSourceIncidentDeleted(tx, incident.UUID); err != nil {
				return fmt.Errorf("note memories: %w", err)
			}
			if err := handOverToSurvivor(tx, incident.UUID); err != nil {
				return fmt.Errorf("hand over to survivor: %w", err)
			}
			return tx.Delete(&incident).Error
		}); err != nil {
			slog.Error("failed to delete incident record", "uuid", incident.UUID, "error", err)
			result.Errors = append(result.Errors, fmt.Errorf("delete record %s: %w", incident.UUID, err))
		} else {
			result.ExpiredIncidentsDeleted++
			result.ExpiredAlertsDeleted += int(alertsDeleted)
		}
	}
}

// cleanupExpiredEvents deletes events received before the retention cutoff.
// An event that still points at an existing incident is kept: the incident's
// history (which alerts and reports joined it) stays complete for as long as
// the incident exists.
func (s *RetentionService) cleanupExpiredEvents(retentionDays int, result *CleanupResult) {
	if !s.db.Migrator().HasTable(&database.Event{}) {
		return
	}
	cutoff := time.Now().AddDate(0, 0, -retentionDays)
	del := s.db.Where("received_at < ?", cutoff).
		Where("incident_uuid IS NULL OR incident_uuid = '' OR NOT EXISTS (SELECT 1 FROM incidents WHERE incidents.uuid = events.incident_uuid)").
		Delete(&database.Event{})
	if del.Error != nil {
		result.Errors = append(result.Errors, fmt.Errorf("delete expired events: %w", del.Error))
		return
	}
	result.ExpiredEventsDeleted = int(del.RowsAffected)
}

// sourceIncidentDeletedNote is appended to the evidence note of the agent
// memories of a deleted incident: their support is gone, and Dreaming
// reviews them. Operator rows and confirmed memories are left alone.
const sourceIncidentDeletedNote = "source incident deleted"

// noteSourceIncidentDeleted marks the agent memories of incidentUUID. The
// note is appended in SQL (both dialects have || and substr) and capped at
// the column size; a memory that already carries it is skipped.
func noteSourceIncidentDeleted(tx *gorm.DB, incidentUUID string) error {
	if !tx.Migrator().HasTable(&database.Memory{}) {
		return nil
	}
	return tx.Exec(`UPDATE memories SET evidence_note = substr(CASE WHEN COALESCE(evidence_note, '') = '' THEN ? ELSE evidence_note || ' (' || ? || ')' END, 1, 500)
		WHERE incident_uuid = ? AND (created_by IS NULL OR created_by <> 'operator') AND evidence <> 'confirmed' AND COALESCE(evidence_note, '') NOT LIKE ?`,
		sourceIncidentDeletedNote, sourceIncidentDeletedNote, incidentUUID, "%"+sourceIncidentDeletedNote+"%").Error
}

// handOverToSurvivor keeps the merge redirect of incidentUUID alive after its
// row is deleted: the incidents merged into it move to its survivor, and the
// memory uses counted as it get the survivor in survivor_uuid, so a memory's
// incident count does not rise. incident_uuid of a use stays: it says which
// incident's runs used the memory. The pointer is read here, not from the
// caller's list: an earlier delete can have moved it.
// Not a merged incident: nothing to do.
func handOverToSurvivor(tx *gorm.DB, incidentUUID string) error {
	var inc database.Incident
	if err := tx.Select("merged_into_uuid").Where("uuid = ?", incidentUUID).Limit(1).Find(&inc).Error; err != nil {
		return err
	}
	if inc.MergedIntoUUID == "" {
		return nil
	}
	// UpdateColumn: updated_at can be the expiry clock of a merged incident.
	if err := tx.Model(&database.Incident{}).Where("merged_into_uuid = ?", incidentUUID).
		UpdateColumn("merged_into_uuid", inc.MergedIntoUUID).Error; err != nil {
		return err
	}
	if !tx.Migrator().HasTable(&database.MemoryUse{}) {
		return nil
	}
	return tx.Model(&database.MemoryUse{}).Where("incident_uuid = ? OR survivor_uuid = ?", incidentUUID, incidentUUID).
		UpdateColumn("survivor_uuid", inc.MergedIntoUUID).Error
}

// clearRunWork empties the payload columns of the runs selected by q. The
// rows and their metric columns stay: they feed per-model statistics.
func clearRunWork(q *gorm.DB) error {
	return q.Model(&database.AgentRun{}).Updates(map[string]interface{}{
		"full_log":   "",
		"response":   "",
		"session_id": "",
	}).Error
}

// cleanupExpiredRequests clears the work of request scopes (agent work that
// is not an incident) whose newest run finished before the cutoff, and
// removes their work directories. A scope with a run still in flight is
// skipped. Scopes whose work is already cleared are not selected again.
func (s *RetentionService) cleanupExpiredRequests(retentionDays int, result *CleanupResult) {
	cutoff := time.Now().AddDate(0, 0, -retentionDays)
	var scopes []string
	err := s.db.Model(&database.AgentRun{}).
		Select("scope_uuid").
		Where("(incident_uuid IS NULL OR incident_uuid = '') AND scope_uuid <> ''").
		Group("scope_uuid").
		Having("MAX(COALESCE(completed_at, started_at)) < ? AND SUM(CASE WHEN status = ? THEN 1 ELSE 0 END) = 0 AND MAX(CASE WHEN full_log <> '' OR response <> '' THEN 1 ELSE 0 END) = 1",
			cutoff, string(database.AgentRunStatusRunning)).
		Pluck("scope_uuid", &scopes).Error
	if err != nil {
		result.Errors = append(result.Errors, fmt.Errorf("query expired requests: %w", err))
		return
	}
	if len(scopes) == 0 {
		return
	}
	absDataDir, err := filepath.EvalSymlinks(s.dataDir)
	if err != nil {
		if !os.IsNotExist(err) {
			result.Errors = append(result.Errors, fmt.Errorf("resolve data dir: %w", err))
			return
		}
		absDataDir = s.dataDir
	}
	for _, scope := range scopes {
		if !s.removeScopeDir(scope, absDataDir, result) {
			continue
		}
		if err := clearRunWork(s.db.Where("scope_uuid = ?", scope)); err != nil {
			result.Errors = append(result.Errors, fmt.Errorf("clear request %s: %w", scope, err))
			continue
		}
		result.ExpiredRequestsCleared++
	}
}

// removeScopeDir removes the work directory of an incident or request scope
// (<dataDir>/<uuid>). Returns true if the directory was successfully removed
// or didn't exist.
func (s *RetentionService) removeScopeDir(scopeUUID, absDataDir string, result *CleanupResult) bool {
	if scopeUUID == "" {
		return true
	}
	workDir := filepath.Join(s.dataDir, scopeUUID)

	// Resolve symlinks to prevent path traversal via a symlinked directory
	absWorkDir, err := filepath.EvalSymlinks(workDir)
	if err != nil {
		if os.IsNotExist(err) {
			return true // Directory already gone
		}
		result.Errors = append(result.Errors, fmt.Errorf("resolve dir %s: %w", scopeUUID, err))
		return false
	}
	if !strings.HasPrefix(absWorkDir, absDataDir+string(os.PathSeparator)) {
		result.Errors = append(result.Errors, fmt.Errorf("working dir %q for %s is outside data dir, skipping", workDir, scopeUUID))
		return false
	}

	bytesFreed, sizeErr := dirSize(absWorkDir)
	if sizeErr != nil {
		if os.IsNotExist(sizeErr) {
			return true // Directory already gone
		}
		slog.Warn("failed to calculate dir size, proceeding with removal", "uuid", scopeUUID, "error", sizeErr)
		bytesFreed = 0
	}

	if err := os.RemoveAll(absWorkDir); err != nil {
		slog.Error("failed to remove work directory", "uuid", scopeUUID, "dir", absWorkDir, "error", err)
		result.Errors = append(result.Errors, fmt.Errorf("remove dir %s: %w", scopeUUID, err))
		return false
	}

	result.ExpiredDirsDeleted++
	result.ExpiredBytesFreed += bytesFreed
	return true
}

// cleanupOrphanedDirectories removes directories in dataDir that belong to no
// incident and to no request scope that still holds work.
func (s *RetentionService) cleanupOrphanedDirectories(result *CleanupResult) {
	entries, err := os.ReadDir(s.dataDir)
	if err != nil {
		if os.IsNotExist(err) {
			return
		}
		result.Errors = append(result.Errors, fmt.Errorf("read data dir: %w", err))
		return
	}

	// Collect candidate directories (must be valid UUIDs and not recently modified)
	type candidate struct {
		name string
		path string
	}
	var candidates []candidate
	var candidateUUIDs []string
	gracePeriod := time.Now().Add(-1 * time.Hour)

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		dirName := entry.Name()

		// Only consider directories with valid UUID names
		if _, err := uuid.Parse(dirName); err != nil {
			continue
		}

		// Skip recently modified directories to avoid racing with incident creation
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if info.ModTime().After(gracePeriod) {
			continue
		}

		dirPath := filepath.Join(s.dataDir, dirName)
		candidates = append(candidates, candidate{name: dirName, path: dirPath})
		candidateUUIDs = append(candidateUUIDs, dirName)
	}

	if len(candidates) == 0 {
		return
	}

	// Batch lookup: find which UUIDs exist in the database
	existingUUIDs := make(map[string]bool)
	const batchSize = 500
	for i := 0; i < len(candidateUUIDs); i += batchSize {
		end := i + batchSize
		if end > len(candidateUUIDs) {
			end = len(candidateUUIDs)
		}
		batch := candidateUUIDs[i:end]

		var found []string
		if err := s.db.Model(&database.Incident{}).Where("uuid IN ?", batch).Pluck("uuid", &found).Error; err != nil {
			result.Errors = append(result.Errors, fmt.Errorf("batch check orphans: %w", err))
			return
		}
		// Request scopes own their directory while a run holds work or is
		// still running.
		var scopes []string
		if err := s.db.Model(&database.AgentRun{}).
			Where("scope_uuid IN ? AND (full_log <> '' OR response <> '' OR status = ?)", batch, string(database.AgentRunStatusRunning)).
			Distinct().Pluck("scope_uuid", &scopes).Error; err != nil {
			result.Errors = append(result.Errors, fmt.Errorf("batch check orphan scopes: %w", err))
			return
		}
		for _, u := range append(found, scopes...) {
			existingUUIDs[u] = true
		}
	}

	// Remove orphaned directories
	for _, c := range candidates {
		if existingUUIDs[c.name] {
			continue
		}

		bytesFreed, sizeErr := dirSize(c.path)
		if sizeErr != nil {
			slog.Warn("failed to calculate orphan dir size, proceeding with removal", "dir", c.name, "error", sizeErr)
			bytesFreed = 0
		}

		if err := os.RemoveAll(c.path); err != nil {
			slog.Error("failed to remove orphaned directory", "dir", c.path, "error", err)
			result.Errors = append(result.Errors, fmt.Errorf("remove orphan %s: %w", c.name, err))
		} else {
			result.OrphanedDirsDeleted++
			result.OrphanedBytesFreed += bytesFreed
			slog.Info("removed orphaned incident directory", "dir", c.name, "bytes_freed", bytesFreed)
		}
	}
}

// StartBackgroundCleanup runs RunCleanup on a ticker based on CleanupIntervalHours.
func (s *RetentionService) StartBackgroundCleanup(ctx context.Context) {
	slog.Info("starting retention background cleanup")

	// Run once at startup
	if _, err := s.RunCleanup(); err != nil {
		slog.Error("initial retention cleanup failed", "error", err)
	}

	for {
		settings, err := s.getRetentionSettings()
		if err != nil {
			slog.Error("failed to get retention settings for interval", "error", err)
			// Default to 6 hours on error
			settings = &database.RetentionSettings{CleanupIntervalHours: 6}
		}

		interval := time.Duration(settings.CleanupIntervalHours) * time.Hour
		if interval < time.Hour {
			interval = time.Hour
		}

		select {
		case <-ctx.Done():
			slog.Info("retention background cleanup stopped")
			return
		case <-time.After(interval):
			if _, err := s.RunCleanup(); err != nil {
				slog.Error("retention cleanup failed", "error", err)
			}
		}
	}
}

// getRetentionSettings retrieves the singleton retention settings using the
// service's db instance. Matching on SingletonKey keeps tests and runtime
// behavior aligned with database.GetOrCreateRetentionSettings().
func (s *RetentionService) getRetentionSettings() (*database.RetentionSettings, error) {
	var settings database.RetentionSettings
	err := s.db.Where("singleton_key = ?", "default").First(&settings).Error
	if err == gorm.ErrRecordNotFound {
		return database.DefaultRetentionSettings(), nil
	}
	if err != nil {
		return nil, err
	}
	return &settings, nil
}

// dirSize calculates the total size of a directory and its contents.
func dirSize(path string) (int64, error) {
	var size int64
	err := filepath.Walk(path, func(_ string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() {
			size += info.Size()
		}
		return nil
	})
	return size, err
}
