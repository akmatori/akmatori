package services

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/akmatori/akmatori/internal/alerts"
	"github.com/akmatori/akmatori/internal/database"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// InsertFiringAlert inserts the initial alerts row (status=firing) for a newly
// spawned incident. Called immediately after SpawnIncidentManager succeeds.
// decision is one of "new_incident", "not_evaluated"; reasoning is the
// correlator's explanation (empty when not evaluated).
func (s *SkillService) InsertFiringAlert(ctx context.Context, incidentUUID string, sourceUUID string, alert alerts.NormalizedAlert, decision, reasoning string) error {
	firedAt := time.Now()
	if alert.StartedAt != nil {
		firedAt = *alert.StartedAt
	}
	fingerprint := ComputeAlertFingerprint(sourceUUID, alert.AlertName, alert.TargetHost)
	row := database.Alert{
		UUID:                 uuid.New().String(),
		IncidentUUID:         incidentUUID,
		Status:               database.AlertStatusFiring,
		Fingerprint:          fingerprint,
		SourceUUID:           sourceUUID,
		SourceFingerprint:    alert.SourceFingerprint,
		AlertName:            alert.AlertName,
		TargetHost:           alert.TargetHost,
		FiredAt:              firedAt,
		RawPayload:           alert.RawPayload,
		EventUUID:            alert.EventUUID,
		CorrelationDecision:  decision,
		CorrelationReasoning: reasoning,
	}
	result := s.db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
	if result.Error != nil {
		return fmt.Errorf("InsertFiringAlert: %w", result.Error)
	}
	if result.RowsAffected == 0 {
		// Unique constraint fired: another process already claimed this alert.
		// Record that the alerting system re-sent it so the incident's activity
		// clock advances (see bumpAlertLastSeen).
		bumpAlertLastSeen(s.db.WithContext(ctx), sourceUUID, alert.SourceFingerprint, time.Now())
		linkEventToFiringAlert(s.db.WithContext(ctx), alert.EventUUID, sourceUUID, alert.SourceFingerprint)
		return ErrAlertAlreadyClaimed
	}
	linkEventToAlert(s.db.WithContext(ctx), alert.EventUUID, row.UUID, incidentUUID)
	return nil
}

// linkEventToAlert stamps the events row an alert came from with the alert
// and incident it created or joined. Best-effort: the event link only feeds
// the Events feed, so a failure is logged and never fails the alert path.
func linkEventToAlert(db *gorm.DB, eventUUID, alertUUID, incidentUUID string) {
	if eventUUID == "" {
		return
	}
	if err := db.Model(&database.Event{}).Where("uuid = ?", eventUUID).
		Updates(map[string]interface{}{"alert_uuid": alertUUID, "incident_uuid": incidentUUID}).Error; err != nil {
		slog.Warn("link event to alert failed", "event_uuid", eventUUID, "alert_uuid", alertUUID, "err", err)
	}
}

// linkEventToScope stamps the request work a request event started or
// continued. Best-effort, like linkEventToAlert.
func linkEventToScope(db *gorm.DB, eventUUID, scopeUUID string) {
	if eventUUID == "" {
		return
	}
	if err := db.Model(&database.Event{}).Where("uuid = ?", eventUUID).
		Update("scope_uuid", scopeUUID).Error; err != nil {
		slog.Warn("link event to request scope failed", "event_uuid", eventUUID, "scope_uuid", scopeUUID, "err", err)
	}
}

// linkEventToFiringAlert links an event whose alert insert hit the
// uniq_firing_alert slot to the row that holds that slot (a re-send of an
// alert that is still firing).
func linkEventToFiringAlert(db *gorm.DB, eventUUID, sourceUUID, sourceFingerprint string) {
	if eventUUID == "" || sourceFingerprint == "" {
		return
	}
	var existing database.Alert
	if err := db.Select("uuid, incident_uuid").
		Where("source_uuid = ? AND source_fingerprint = ? AND status = ? AND resolved_at IS NULL",
			sourceUUID, sourceFingerprint, string(database.AlertStatusFiring)).
		Limit(1).Find(&existing).Error; err != nil || existing.UUID == "" {
		return
	}
	linkEventToAlert(db, eventUUID, existing.UUID, existing.IncidentUUID)
}

// LinkFollowerEvent links the event of a singleflight follower: concurrent
// copies of one alert record one event each, but only the leader runs the
// alert path (insert or link). After the leader finished, the follower's
// event points at the firing alert of the same source and identity (the
// source fingerprint, else the name+host fingerprint). Best-effort.
func LinkFollowerEvent(db *gorm.DB, eventUUID, sourceUUID string, alert alerts.NormalizedAlert) {
	if db == nil || eventUUID == "" {
		return
	}
	q := db.Select("uuid, incident_uuid").
		Where("source_uuid = ? AND status = ? AND resolved_at IS NULL", sourceUUID, string(database.AlertStatusFiring))
	if alert.SourceFingerprint != "" {
		q = q.Where("source_fingerprint = ?", alert.SourceFingerprint)
	} else {
		q = q.Where("fingerprint = ?", ComputeAlertFingerprint(sourceUUID, alert.AlertName, alert.TargetHost))
	}
	var existing database.Alert
	if err := q.Order("fired_at DESC").Limit(1).Find(&existing).Error; err != nil || existing.UUID == "" {
		return
	}
	linkEventToAlert(db, eventUUID, existing.UUID, existing.IncidentUUID)
}

// bumpAlertLastSeen records a re-send of an already-firing alert on the row
// that owns the uniq_firing_alert index slot for (sourceUUID,
// sourceFingerprint). Sources that keep a stable fingerprint across re-sends
// hit OnConflict-DoNothing on every repeat, so without this the row's
// timestamps freeze at the first fire and the incident looks inactive to the
// stale-close sweep and the fingerprint fast path.
//
// seenAt must be receipt time, NOT the alert's own start time: Alertmanager
// and friends send a constant startsAt on every re-send, so recording that
// would advance nothing and defeat the whole point.
//
// Best-effort: a failure here only costs activity resolution, never
// correctness of the insert that triggered it, so errors are logged and
// swallowed. Empty fingerprints are skipped — they are excluded from the
// partial unique index, so they never conflict in the first place.
func bumpAlertLastSeen(db *gorm.DB, sourceUUID, sourceFingerprint string, seenAt time.Time) {
	if sourceFingerprint == "" {
		return
	}
	err := db.Model(&database.Alert{}).
		Where("source_uuid = ? AND source_fingerprint = ? AND status = ? AND resolved_at IS NULL",
			sourceUUID, sourceFingerprint, string(database.AlertStatusFiring)).
		Update("last_seen_at", seenAt).Error
	if err != nil {
		slog.Warn("bumpAlertLastSeen: could not record alert re-send",
			"source_uuid", sourceUUID, "source_fingerprint", sourceFingerprint, "err", err)
	}
}

// LinkAlertToIncident records an incoming alert against an existing incident
// instead of spawning a new investigation. For monitor-status incidents the
// monitor window is extended so recurrences are visible in the watch period.
//
// The target may have been merged into a survivor between the correlator's
// candidate fetch and this call (the LLM verdict takes seconds; the merge
// goroutine fires at investigation completion). Attaching to the merged row
// would strand the alert on a hidden incident with no monitor extension, so
// the link follows merged_into_uuid to the live survivor first.
func (s *SkillService) LinkAlertToIncident(ctx context.Context, incidentUUID string, sourceUUID string, alert alerts.NormalizedAlert, confidence float64, reasoning string) error {
	// The event link runs after commit: it is best-effort, and a failed
	// statement inside the transaction would abort it on PostgreSQL.
	var linkedAlertUUID string
	duplicate := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		incident, err := loadLinkTargetTx(tx, incidentUUID)
		if err != nil {
			return err
		}
		incidentUUID = incident.UUID

		now := time.Now()
		firedAt := now
		if alert.StartedAt != nil {
			firedAt = *alert.StartedAt
		}
		fingerprint := ComputeAlertFingerprint(sourceUUID, alert.AlertName, alert.TargetHost)
		row := database.Alert{
			UUID:                  uuid.New().String(),
			IncidentUUID:          incidentUUID,
			Status:                database.AlertStatusFiring,
			Fingerprint:           fingerprint,
			SourceUUID:            sourceUUID,
			SourceFingerprint:     alert.SourceFingerprint,
			AlertName:             alert.AlertName,
			TargetHost:            alert.TargetHost,
			FiredAt:               firedAt,
			RawPayload:            alert.RawPayload,
			EventUUID:             alert.EventUUID,
			Correlated:            true,
			CorrelationConfidence: &confidence,
			CorrelationReasoning:  reasoning,
			CorrelationDecision:   "linked",
		}
		result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
		if result.Error != nil {
			return fmt.Errorf("LinkAlertToIncident: insert alert: %w", result.Error)
		}
		if result.RowsAffected == 0 {
			// Duplicate alert already linked; do not extend the monitor window.
			// Still record the re-send so the activity clock advances. `now` is
			// receipt time — see bumpAlertLastSeen on why firedAt is wrong here.
			bumpAlertLastSeen(tx, sourceUUID, alert.SourceFingerprint, now)
			duplicate = true
			return nil
		}
		linkedAlertUUID = row.UUID

		if incident.Status == database.IncidentStatusMonitor {
			var settings database.GeneralSettings
			tx.First(&settings) // ignore error: zero value gives 60-min default
			window := settings.GetAlertMonitorWindow()
			newUntil := now.Add(window)
			if err := tx.Model(&database.Incident{}).
				Where("uuid = ?", incidentUUID).
				Updates(map[string]interface{}{
					"monitor_until": &newUntil,
				}).Error; err != nil {
				return fmt.Errorf("LinkAlertToIncident: extend monitor window: %w", err)
			}
		}

		return nil
	})
	if err != nil {
		return err
	}
	if duplicate {
		linkEventToFiringAlert(s.db.WithContext(ctx), alert.EventUUID, sourceUUID, alert.SourceFingerprint)
	} else {
		linkEventToAlert(s.db.WithContext(ctx), alert.EventUUID, linkedAlertUUID, incidentUUID)
	}
	return nil
}

// linkRedirectMaxHops bounds how far loadLinkTargetTx follows the
// merged_into_uuid chain. Merges only flow newer→older so real chains are
// short; the cap is a corrupted-data backstop, not an expected depth.
const linkRedirectMaxHops = 5

// loadLinkTargetTx loads and row-locks the incident an alert should attach
// to, following merged_into_uuid redirects to the surviving incident. Each
// hop is locked in turn so the final target cannot be merged away underneath
// the caller. A merged row with no forward pointer (or a chain exceeding the
// hop cap) is returned as-is — attaching to it beats dropping the alert.
func loadLinkTargetTx(tx *gorm.DB, incidentUUID string) (*database.Incident, error) {
	uuid := incidentUUID
	for hop := 0; ; hop++ {
		var incident database.Incident
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("uuid = ?", uuid).First(&incident).Error; err != nil {
			return nil, fmt.Errorf("LinkAlertToIncident: load incident %s: %w", uuid, err)
		}
		if incident.Status != database.IncidentStatusMerged || incident.MergedIntoUUID == "" {
			return &incident, nil
		}
		if hop >= linkRedirectMaxHops {
			slog.Warn("LinkAlertToIncident: merged_into_uuid chain exceeds hop cap; attaching to merged row",
				"incident", incidentUUID, "stopped_at", uuid)
			return &incident, nil
		}
		slog.Info("LinkAlertToIncident: redirecting link from merged incident to survivor",
			"merged", uuid, "survivor", incident.MergedIntoUUID)
		uuid = incident.MergedIntoUUID
	}
}

// countFiringAlerts returns the number of still-firing alerts linked to the
// given incident. Callers that need a consistent count should run this
// inside the same transaction as a row lock on the incident (see
// ResolveAlertTx, CloseIncident, UpdateIncidentComplete) to avoid racing a
// concurrent LinkAlertToIncident/resolve.
func countFiringAlerts(tx *gorm.DB, incidentUUID string) (int64, error) {
	var firingCount int64
	err := tx.Model(&database.Alert{}).
		Where("incident_uuid = ? AND status = ? AND resolved_at IS NULL",
			incidentUUID, string(database.AlertStatusFiring)).
		Count(&firingCount).Error
	return firingCount, err
}

// ResolveAlertTx marks alert resolved and, if it was the incident's last
// firing alert, advances the incident's monitor-mode state: an already-
// monitor incident gets its monitor_until shortened to resolvedAt+window (if
// that is sooner than the existing deadline); a completed incident that was
// held out of monitor mode by UpdateIncidentComplete (because alerts were
// still firing at investigation-completion time) is promoted to monitor now,
// with a fresh monitor_until. Runs entirely within the caller's transaction.
// resolvedBy (database.AlertResolvedBy*) says who resolved it.
func ResolveAlertTx(tx *gorm.DB, alert *database.Alert, resolvedAt time.Time, resolvedBy string) error {
	if err := tx.Model(alert).Updates(map[string]interface{}{
		"status":      string(database.AlertStatusResolved),
		"resolved_at": resolvedAt,
		"resolved_by": resolvedBy,
	}).Error; err != nil {
		return fmt.Errorf("ResolveAlertTx: mark alert resolved: %w", err)
	}

	// Lock the incident row BEFORE counting remaining firing alerts, so a
	// concurrent LinkAlertToIncident cannot insert a new firing alert between
	// the count and the status/monitor_until update below.
	var incident database.Incident
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("uuid = ?", alert.IncidentUUID).First(&incident).Error; err != nil {
		return fmt.Errorf("ResolveAlertTx: load incident: %w", err)
	}

	if incident.Status != database.IncidentStatusCompleted &&
		incident.Status != database.IncidentStatusMonitor {
		return nil
	}

	firingCount, err := countFiringAlerts(tx, alert.IncidentUUID)
	if err != nil {
		return fmt.Errorf("ResolveAlertTx: count firing alerts: %w", err)
	}
	if firingCount > 0 {
		return nil // active alerts remain; leave incident status/monitor_until unchanged
	}

	settings, err := database.GetOrCreateGeneralSettings()
	if err != nil {
		slog.Warn("ResolveAlertTx: could not load settings, skipping monitor transition", "err", err)
		return nil
	}
	window := settings.GetAlertMonitorWindow()
	newUntil := resolvedAt.Add(window)

	if incident.Status == database.IncidentStatusMonitor {
		if incident.MonitorUntil == nil || newUntil.Before(*incident.MonitorUntil) {
			if err := tx.Model(&incident).Update("monitor_until", newUntil).Error; err != nil {
				return fmt.Errorf("ResolveAlertTx: shorten monitor_until: %w", err)
			}
		}
		return nil
	}

	// incident.Status == Completed and this was the last firing alert: promote
	// to monitor now.
	if err := tx.Model(&incident).Updates(map[string]interface{}{
		"status":        database.IncidentStatusMonitor,
		"monitor_until": &newUntil,
	}).Error; err != nil {
		return fmt.Errorf("ResolveAlertTx: promote to monitor: %w", err)
	}
	return nil
}

// ResolveAlert manually marks a firing alert resolved, e.g. from an operator
// action in the UI. Returns ErrAlertAlreadyResolved if the alert is not
// currently firing.
func (s *SkillService) ResolveAlert(ctx context.Context, alertUUID string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var alert database.Alert
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("uuid = ?", alertUUID).First(&alert).Error; err != nil {
			return fmt.Errorf("ResolveAlert: load alert: %w", err)
		}
		if alert.Status != database.AlertStatusFiring {
			return ErrAlertAlreadyResolved
		}
		return ResolveAlertTx(tx, &alert, time.Now(), database.AlertResolvedByOperator)
	})
}

// CloseIncident manually closes an incident, e.g. from an operator action in
// the UI. Returns ErrIncidentAlreadyClosed if already closed. If the
// incident is still pending/running (some investigations get orphaned there
// indefinitely — e.g. a worker disconnect right at spawn, which also leaves
// them absorbing new correlated alerts forever) and/or has firing alerts
// still linked, and confirm is false, returns *ErrConfirmationRequired
// without mutating anything so the caller can prompt the operator with the
// specific reason(s) and retry with confirm=true; confirming resolves all
// linked firing alerts as part of the close regardless of investigation
// status.
func (s *SkillService) CloseIncident(ctx context.Context, incidentUUID string, confirm bool) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var incident database.Incident
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("uuid = ?", incidentUUID).First(&incident).Error; err != nil {
			return fmt.Errorf("CloseIncident: load incident: %w", err)
		}

		if incident.Status == database.IncidentStatusClosed {
			return ErrIncidentAlreadyClosed
		}
		inProgress := incident.Status == database.IncidentStatusPending || incident.Status == database.IncidentStatusRunning

		firingCount, err := countFiringAlerts(tx, incidentUUID)
		if err != nil {
			return fmt.Errorf("CloseIncident: count firing alerts: %w", err)
		}
		if (inProgress || firingCount > 0) && !confirm {
			return &ErrConfirmationRequired{FiringAlertCount: firingCount, InProgress: inProgress}
		}

		now := time.Now()
		if firingCount > 0 {
			if err := tx.Model(&database.Alert{}).
				Where("incident_uuid = ? AND status = ? AND resolved_at IS NULL",
					incidentUUID, string(database.AlertStatusFiring)).
				Updates(map[string]interface{}{
					"status":      string(database.AlertStatusResolved),
					"resolved_at": now,
					"resolved_by": database.AlertResolvedByOperator,
				}).Error; err != nil {
				return fmt.Errorf("CloseIncident: resolve linked alerts: %w", err)
			}
		}

		if err := tx.Model(&incident).Updates(closeIncidentValues(now, database.CloseReasonManual)).Error; err != nil {
			return fmt.Errorf("CloseIncident: update incident: %w", err)
		}
		return nil
	})
	if err == nil && s.extractionKicker != nil {
		s.extractionKicker.Kick()
	}
	return err
}

// closeIncidentValues is the UPDATE every close path applies: the status,
// the close reason, and the post-incident memory extraction queued in the
// same statement, so a closed incident is never left unqueued. A re-close
// after a reopen starts a fresh job (attempts and retry time reset).
func closeIncidentValues(now time.Time, reason string) map[string]interface{} {
	return map[string]interface{}{
		"status":                     database.IncidentStatusClosed,
		"resolved_at":                &now,
		"monitor_until":              nil,
		"closed_reason":              reason,
		"memory_extraction":          database.MemoryExtractionPending,
		"memory_extraction_at":       nil,
		"memory_extraction_error":    "",
		"memory_extraction_attempts": 0,
		"memory_extraction_retry_at": nil,
	}
}

// ExtractionKicker wakes the post-incident memory extractor after a close.
type ExtractionKicker interface {
	Kick()
}

// SetExtractionKicker wires the memory extractor's wake-up; optional.
func (s *SkillService) SetExtractionKicker(k ExtractionKicker) {
	s.extractionKicker = k
}

// UnlinkAlertFromIncident detaches an alert from its current incident and
// spawns a fresh investigation for it. Returns the new incident UUID. It is a
// thin wrapper around MoveAlertToIncident with an empty target.
func (s *SkillService) UnlinkAlertFromIncident(ctx context.Context, alertUUID string) (string, error) {
	return s.MoveAlertToIncident(ctx, alertUUID, "")
}

// MoveAlertToIncident reassigns an alert to a different incident.
//
//   - targetIncidentUUID == "" — spawn a fresh investigation and repoint the
//     alert to it (the "unlink" behaviour). Returns the new incident UUID. The
//     caller is responsible for running the investigation.
//   - targetIncidentUUID != "" — attach the alert to the existing target
//     incident (manual link). No investigation is spawned. Returns the target
//     UUID.
//
// Works for any alert regardless of its correlation state, so origin alerts can
// be reassigned too. Concurrent moves of the same alert are serialised by a
// per-row DB lock: after the initial read the alert row is re-locked and its
// incident assignment re-checked, so only one caller wins; a loser gets
// ErrAlertAlreadyMoved (and, for the spawn path, its orphaned incident cleaned
// up). Returns ErrInvalidMoveTarget when the target does not exist or equals
// the alert's current incident.
func (s *SkillService) MoveAlertToIncident(ctx context.Context, alertUUID, targetIncidentUUID string) (string, error) {
	// Fast pre-check (no lock); the definitive check happens inside the
	// transaction below.
	var alert database.Alert
	if err := s.db.WithContext(ctx).Where("uuid = ?", alertUUID).First(&alert).Error; err != nil {
		return "", fmt.Errorf("MoveAlertToIncident: load alert: %w", err)
	}
	oldIncidentUUID := alert.IncidentUUID

	// --- Link to an existing incident ---------------------------------------
	if targetIncidentUUID != "" {
		if targetIncidentUUID == oldIncidentUUID {
			return "", ErrInvalidMoveTarget
		}
		var target database.Incident
		if err := s.db.WithContext(ctx).Select("uuid", "status").
			Where("uuid = ?", targetIncidentUUID).First(&target).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return "", ErrInvalidMoveTarget
			}
			return "", fmt.Errorf("MoveAlertToIncident: load target incident: %w", err)
		}

		reasoning := "manually linked to " + targetIncidentUUID + " from " + oldIncidentUUID
		txErr := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var locked database.Alert
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("uuid = ?", alertUUID).First(&locked).Error; err != nil {
				return fmt.Errorf("MoveAlertToIncident: lock alert: %w", err)
			}
			if locked.IncidentUUID != oldIncidentUUID {
				return ErrAlertAlreadyMoved
			}
			if err := tx.Model(&database.Alert{}).
				Where("uuid = ?", alertUUID).
				Updates(map[string]interface{}{
					"incident_uuid":          targetIncidentUUID,
					"correlated":             true,
					"correlation_decision":   "linked",
					"correlation_reasoning":  reasoning,
					"correlation_confidence": nil,
				}).Error; err != nil {
				return err
			}
			// Extend the watch window if the target is under monitoring so the
			// freshly-attached alert keeps the incident visible.
			if target.Status == database.IncidentStatusMonitor {
				var settings database.GeneralSettings
				tx.First(&settings) // ignore error: zero value gives default window
				newUntil := time.Now().Add(settings.GetAlertMonitorWindow())
				if err := tx.Model(&database.Incident{}).
					Where("uuid = ?", targetIncidentUUID).
					Update("monitor_until", &newUntil).Error; err != nil {
					return fmt.Errorf("MoveAlertToIncident: extend monitor window: %w", err)
				}
			}
			return nil
		})
		if txErr != nil {
			if errors.Is(txErr, ErrAlertAlreadyMoved) {
				return "", ErrAlertAlreadyMoved
			}
			return "", fmt.Errorf("MoveAlertToIncident: relink alert: %w", txErr)
		}
		return targetIncidentUUID, nil
	}

	// --- Unlink into a fresh incident ---------------------------------------
	alertFingerprint := ComputeAlertFingerprint(alert.SourceUUID, alert.AlertName, alert.TargetHost)
	msg := alert.AlertName
	if alert.TargetHost != "" {
		msg = alert.AlertName + " on " + alert.TargetHost
	}
	incidentCtx := &IncidentContext{
		Source:     "alert",
		SourceID:   alert.UUID,
		SourceKind: database.IncidentSourceKindAlert,
		SourceUUID: alert.SourceUUID,
		Context: database.JSONB{
			"alert_name":        alert.AlertName,
			"target_host":       alert.TargetHost,
			"alert_fingerprint": alertFingerprint,
			"raw_payload":       alert.RawPayload,
		},
		Message: msg,
	}

	// Spawn the new incident (creates dir + DB record) outside the transaction
	// so the OS work is not held under a row lock.
	newIncidentUUID, _, err := s.SpawnIncidentManager(incidentCtx)
	if err != nil {
		return "", fmt.Errorf("MoveAlertToIncident: spawn incident: %w", err)
	}

	markOrphanFailed := func() {
		if markErr := s.db.Model(&database.Incident{}).
			Where("uuid = ?", newIncidentUUID).
			Updates(map[string]interface{}{"status": database.IncidentStatusFailed}).Error; markErr != nil {
			slog.Error("MoveAlertToIncident: failed to mark orphaned incident as failed", "incident", newIncidentUUID, "err", markErr)
		}
		if removeErr := os.RemoveAll(filepath.Join(s.incidentsDir, newIncidentUUID)); removeErr != nil {
			slog.Error("MoveAlertToIncident: failed to remove orphaned incident dir", "incident", newIncidentUUID, "err", removeErr)
		}
	}

	reasoning := "manually unlinked from " + oldIncidentUUID

	// Transactionally lock the alert row and confirm its incident assignment is
	// unchanged. A concurrent move that committed first repoints the row, so the
	// locked re-read shows a different incident_uuid — we detect that and bail.
	txErr := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var locked database.Alert
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("uuid = ?", alertUUID).First(&locked).Error; err != nil {
			return fmt.Errorf("MoveAlertToIncident: lock alert: %w", err)
		}
		if locked.IncidentUUID != oldIncidentUUID {
			return ErrAlertAlreadyMoved
		}
		return tx.Model(&database.Alert{}).
			Where("uuid = ?", alertUUID).
			Updates(map[string]interface{}{
				"incident_uuid":          newIncidentUUID,
				"correlated":             false,
				"correlation_decision":   "new_incident",
				"correlation_reasoning":  reasoning,
				"correlation_confidence": nil,
			}).Error
	})

	if txErr != nil {
		markOrphanFailed()
		if errors.Is(txErr, ErrAlertAlreadyMoved) {
			return "", ErrAlertAlreadyMoved
		}
		return "", fmt.Errorf("MoveAlertToIncident: repoint alert: %w", txErr)
	}

	return newIncidentUUID, nil
}

// IncidentContext contains context for spawning an incident manager
type IncidentContext struct {
	Source     string         // e.g., "zabbix", "slack_mention", "api"
	SourceID   string         // e.g., alert_id, thread_ts
	SourceKind string         // Always "alert": only alerts open incidents
	SourceUUID string         // UUID of the alert source instance / reporter channel
	Context    database.JSONB // Event details
	Message    string         // Original message/alert text for title generation
}

// SpawnIncidentManager opens an incident: the work directory (AGENTS.md
// under the incident-manager root) and the incidents row. Only alerts open
// incidents; request work uses PrepareRequestScope. The agent runs that
// work on the incident are created with BeginRun.
//
// Returns the new incident UUID + working directory.
func (s *SkillService) SpawnIncidentManager(ctx *IncidentContext) (string, string, error) {
	incidentUUID := uuid.New().String()
	incidentDir, err := s.prepareScopeDir("incident-manager", incidentUUID, scopeKindIncident)
	if err != nil {
		return "", "", err
	}

	// NOTE: Tool credentials are NOT written to incident directory
	// They are fetched by MCP Gateway at execution time for security

	// Use fast fallback title immediately to avoid blocking on LLM call.
	// The LLM-generated title is updated asynchronously in the background.
	titleGen := NewTitleGenerator(s.oneShotLLMCaller)
	title := titleGen.GenerateFallbackTitle(ctx.Message, ctx.Source)

	// Read alert fingerprint from context if set (alert-sourced incidents only).
	alertFingerprint, _ := ctx.Context["alert_fingerprint"].(string)

	sourceKind := ctx.SourceKind
	if sourceKind == "" {
		sourceKind = database.IncidentSourceKindAlert
	}
	incident := &database.Incident{
		UUID:             incidentUUID,
		Source:           ctx.Source,
		SourceID:         ctx.SourceID,
		SourceKind:       sourceKind,
		SourceUUID:       ctx.SourceUUID,
		Title:            title,
		Status:           database.IncidentStatusPending,
		Context:          ctx.Context,
		AlertFingerprint: alertFingerprint,
	}

	if err := s.db.Create(incident).Error; err != nil {
		return "", "", fmt.Errorf("failed to create incident record: %w", err)
	}

	// Generate LLM title in background and update DB when ready
	if ctx.Message != "" && len(ctx.Message) >= 10 {
		go func() {
			generatedTitle, err := titleGen.GenerateTitle(ctx.Message, ctx.Source)
			if err != nil {
				slog.Warn("background title generation failed", "incident", incidentUUID, "err", err)
				return
			}
			if generatedTitle != "" && generatedTitle != title {
				if err := s.db.Model(&database.Incident{}).Where("uuid = ?", incidentUUID).
					Update("title", generatedTitle).Error; err != nil {
					slog.Warn("failed to update incident title", "incident", incidentUUID, "err", err)
				} else {
					slog.Info("updated incident title", "incident", incidentUUID, "title", generatedTitle)
				}
			}
		}()
	}

	return incidentUUID, incidentDir, nil
}

// PrepareRequestScope creates the work directory for new request work (a
// Slack thread, an API task, a cron tick, a proposal chat). The scope is the
// request event's UUID, so the event and its runs share one id; a request
// whose event was not recorded gets a fresh UUID. No row is written: the
// runs (BeginRun) and the event are the request's records.
//
// rootSkillName is one of "incident-manager" (Slack/API requests),
// "cron-agent" or "proposal-editor".
func (s *SkillService) PrepareRequestScope(rootSkillName, eventUUID string) (string, string, error) {
	scopeUUID := eventUUID
	if scopeUUID == "" {
		scopeUUID = uuid.New().String()
	}
	dir, err := s.prepareScopeDir(rootSkillName, scopeUUID, scopeKindRequest)
	if err != nil {
		return "", "", err
	}
	return scopeUUID, dir, nil
}

// EnsureScopeDir makes sure a follow-up turn of existing work has its work
// directory. Retention may have removed the directory of old request work;
// the follow-up then gets a fresh AGENTS.md. Existing directories are left
// alone.
func (s *SkillService) EnsureScopeDir(rootSkillName, scopeUUID string) error {
	dir := filepath.Join(s.incidentsDir, scopeUUID)
	if _, err := os.Stat(filepath.Join(dir, "AGENTS.md")); err == nil {
		return nil
	}
	kind := scopeKindRequest
	if s.isIncidentScope(scopeUUID) {
		kind = scopeKindIncident
	}
	_, err := s.prepareScopeDir(rootSkillName, scopeUUID, kind)
	return err
}

// isIncidentScope reports whether scopeUUID is an incident (alert work).
func (s *SkillService) isIncidentScope(scopeUUID string) bool {
	if s.db == nil {
		return false
	}
	var n int64
	if err := s.db.Model(&database.Incident{}).Where("uuid = ?", scopeUUID).Count(&n).Error; err != nil {
		return false
	}
	return n > 0
}

// prepareScopeDir creates the work directory of a scope and writes its
// AGENTS.md. The root skill's prompt becomes the AGENTS.md root (the file
// pi-mono reads when starting a session); cross-incident memory recall is
// appended below the prompt, with the run kind's memory-write guidance.
func (s *SkillService) prepareScopeDir(rootSkillName, scopeUUID string, kind scopeKind) (string, error) {
	// 0777 so the agent worker (UID 1001) can create files
	dir := filepath.Join(s.incidentsDir, scopeUUID)
	if err := os.MkdirAll(dir, 0777); err != nil {
		return "", fmt.Errorf("failed to create work directory: %w", err)
	}
	// Ensure directory has correct permissions even if parent existed
	if err := os.Chmod(dir, 0777); err != nil {
		slog.Error("failed to chmod work directory", "dir", dir, "err", err)
	}
	if err := s.generateAgentsMd(filepath.Join(dir, "AGENTS.md"), rootSkillName, scopeUUID, kind); err != nil {
		return "", fmt.Errorf("failed to generate AGENTS.md: %w", err)
	}
	return dir, nil
}

// RunStart describes one agent run before it is dispatched.
type RunStart struct {
	// ScopeUUID is the work scope: the incident UUID for incident work, the
	// request scope for request work.
	ScopeUUID string
	// IncidentUUID is set for incident work; it is also the scope.
	IncidentUUID string
	// EventUUID is the event that triggered the run.
	EventUUID  string
	SourceKind string
	SourceUUID string
	RootSkill  string
	// SlackChannelID/SlackThreadTS: the thread a request run answers in.
	SlackChannelID string
	SlackThreadTS  string
	// FallbackFrom/FallbackReason: the config the run was meant to use and
	// why it does not (see database.AgentRun). Empty in the normal case.
	FallbackFrom   string
	FallbackReason string
}

// BeginRun creates the agent_runs row of a run before it is dispatched and
// returns its run_id; pass it to IncidentRunner.StartIncident. Incident work
// moves the incident to running. A request event is linked to its scope.
func (s *SkillService) BeginRun(start RunStart) (string, error) {
	scope := start.ScopeUUID
	if scope == "" {
		scope = start.IncidentUUID
	}
	if start.IncidentUUID != "" && start.SourceKind == "" {
		// A follow-up turn on an incident (a Slack reply in its thread)
		// matches formatting rules as the incident's own trigger.
		var inc database.Incident
		if err := s.db.Select("source_kind, source_uuid").Where("uuid = ?", start.IncidentUUID).
			Limit(1).Find(&inc).Error; err == nil {
			start.SourceKind, start.SourceUUID = inc.SourceKind, inc.SourceUUID
		}
	}
	run := &database.AgentRun{
		ScopeUUID:      scope,
		IncidentUUID:   start.IncidentUUID,
		EventUUID:      start.EventUUID,
		SourceKind:     start.SourceKind,
		SourceUUID:     start.SourceUUID,
		RootSkill:      start.RootSkill,
		WorkingDir:     filepath.Join(s.incidentsDir, scope),
		SlackChannelID: start.SlackChannelID,
		SlackThreadTS:  start.SlackThreadTS,
		FallbackFrom:   start.FallbackFrom,
		FallbackReason: start.FallbackReason,
	}
	if err := database.BeginAgentRun(s.db, run); err != nil {
		return "", fmt.Errorf("failed to create agent run: %w", err)
	}
	if start.IncidentUUID != "" {
		if err := s.UpdateIncidentStatus(start.IncidentUUID, database.IncidentStatusRunning); err != nil {
			slog.Warn("failed to set incident running", "incident", start.IncidentUUID, "err", err)
		}
	} else {
		linkEventToScope(s.db, start.EventUUID, scope)
	}
	return run.RunID, nil
}

// UpdateRunLog replaces a run's streamed log (progress while it runs).
func (s *SkillService) UpdateRunLog(runID, fullLog string) error {
	if err := s.db.Model(&database.AgentRun{}).Where("run_id = ?", runID).Update("full_log", database.CleanText(fullLog)).Error; err != nil {
		return fmt.Errorf("failed to update run log: %w", err)
	}
	return nil
}

// RunOutcome is what a finished run stores.
type RunOutcome = database.AgentRunResult

// FinishRun stores a finished run's log, answer and session, and finishes
// the incident it worked on (see completeIncident). Agents write memories
// through the gateway during the run; when the memories changed, a detached
// goroutine regenerates every SKILL.md (each embeds its scope's manifest)
// and refreshes the read-only disk mirror.
func (s *SkillService) FinishRun(runID string, outcome RunOutcome) error {
	var run database.AgentRun
	if err := s.db.Select("run_id, incident_uuid").Where("run_id = ?", runID).First(&run).Error; err != nil {
		return fmt.Errorf("failed to load run %s: %w", runID, err)
	}
	if err := database.FinishAgentRun(s.db, runID, outcome); err != nil {
		return fmt.Errorf("failed to store run %s: %w", runID, err)
	}
	now := time.Now()
	// The memories the answer relied on (read from the manifest without a
	// memory.get) are recorded here; gateway reads record themselves.
	if s.memoryCiter != nil && !outcome.Failed && outcome.Response != "" {
		if n := s.memoryCiter.RecordCitedMemories(runID, run.IncidentUUID, outcome.Response); n > 0 {
			slog.Info("recorded cited memories", "run", runID, "count", n)
		}
	}

	if run.IncidentUUID != "" {
		status := database.IncidentStatusCompleted
		if outcome.Failed {
			status = database.IncidentStatusFailed
		}
		if err := s.completeIncident(run.IncidentUUID, status, now); err != nil {
			return err
		}
	}

	// SKILL.md manifests are regenerated whether or not the disk mirror is
	// wired (RefreshAfterMemoryChange skips the mirror on its own).
	if s.db != nil {
		s.memoryRefreshWG.Add(1)
		go func() {
			defer s.memoryRefreshWG.Done()
			s.RefreshAfterMemoryChange(runID)
		}()
	}
	return nil
}

// memoryFingerprintNow returns count + newest updated_at of the memories
// table. A create, an update and a delete each change it.
func (s *SkillService) memoryFingerprintNow() (string, error) {
	var row struct {
		N   int64
		Max database.FlexTime
	}
	if err := s.db.Model(&database.Memory{}).Select("COUNT(*) AS n, MAX(updated_at) AS max").Scan(&row).Error; err != nil {
		return "", err
	}
	return fmt.Sprintf("%d/%d", row.N, row.Max.Time.UnixNano()), nil
}

// memoryImportDone reports whether IngestDiskMemoriesOnce has completed.
func memoryImportDone(db *gorm.DB) bool {
	var n int64
	if err := db.Model(&database.SystemSetting{}).Where("key = ?", SystemSettingMemoryDiskIngestedAt).Count(&n).Error; err != nil {
		return false
	}
	return n > 0
}

// RefreshAfterMemoryChange regenerates every SKILL.md and the disk mirror
// when the memories changed since the last refresh. Errors are logged and the
// refresh is tried again by the next finished run. runID is for the log only.
func (s *SkillService) RefreshAfterMemoryChange(runID string) {
	s.memoryMu.Lock()
	defer s.memoryMu.Unlock()
	fp, err := s.memoryFingerprintNow()
	if err != nil {
		slog.Warn("memory refresh: read fingerprint", "run", runID, "err", err)
		return
	}
	if fp == s.memoryFingerprint {
		return
	}
	ok := true
	if err := s.RegenerateAllSkillMds(); err != nil {
		slog.Warn("memory refresh: regenerate SKILL.md files", "run", runID, "err", err)
		ok = false
	}
	// The mirror sync deletes files with no row, so it waits for the
	// one-time import of the old disk files (IngestDiskMemoriesOnce).
	if s.memoryRefresher != nil && memoryImportDone(s.db) {
		if err := s.memoryRefresher.SyncMemoryFiles(); err != nil {
			slog.Warn("memory refresh: sync memory files", "run", runID, "err", err)
			ok = false
		}
	}
	// Keep the old fingerprint after a failure, so the next finished run
	// tries again even when no memory changed in between.
	if ok {
		s.memoryFingerprint = fp
	}
}

// generateAgentsMd renders the AGENTS.md file for a fresh agent invocation.
// pi-mono reads this file from the workspace root (agentDir parameter); the
// rootSkillName drives both the header title and the prompt body so a cron
// run gets the "cron-agent" prompt while an alert-driven run keeps the
// "incident-manager" framing. Skills are discovered by pi-mono's
// DefaultResourceLoader via additionalSkillPaths, so only the root prompt is
// written here.
//
// The cross-incident "global" memory manifest is appended below the prompt
// regardless of root skill so the agent sees a small, always-up-to-date
// summary of long-lived facts and operator feedback before any tool call.
// Full bodies are fetched on demand with memory.get. The
// uploaded context files follow as a "Reference files" list, so the agent
// knows what is mounted at /akmatori/context/ without a skill [[reference]].
func (s *SkillService) generateAgentsMd(path string, rootSkillName string, incidentUUID string, kind scopeKind) error {
	// Get the root system skill's prompt. Falls back to the hardcoded default
	// when the on-disk skill row is absent (fresh install pre-seed) so the
	// agent still receives a usable instruction.
	prompt, err := s.GetSkillPrompt(rootSkillName)
	if err != nil {
		switch rootSkillName {
		case "cron-agent":
			prompt = database.DefaultCronAgentPrompt
		case "proposal-editor":
			prompt = database.DefaultProposalEditorPrompt
		default:
			prompt = database.DefaultIncidentManagerPrompt
		}
	}

	var sb strings.Builder
	sb.WriteString("# ")
	sb.WriteString(rootSkillHeader(rootSkillName))
	sb.WriteString("\n\n")
	sb.WriteString(prompt)
	sb.WriteString("\n")
	sb.WriteString(s.renderMemoryRecallSectionFor(MemoryScopeGlobal, kind))
	sb.WriteString(s.renderContextFilesSection())

	if err := writeFileAtomic(path, []byte(sb.String()), 0644); err != nil {
		return fmt.Errorf("failed to write AGENTS.md: %w", err)
	}

	return nil
}

// rootSkillHeader returns the human-readable AGENTS.md header for the supplied
// system skill name. Centralised so any future system skill bootstraps with
// the same title pattern as the two existing roots.
func rootSkillHeader(rootSkillName string) string {
	switch rootSkillName {
	case "cron-agent":
		return "Cron Agent"
	case "proposal-editor":
		return "Proposal Editor"
	default:
		return "Incident Manager"
	}
}

// UpdateIncidentStatus updates the status of an incident.
func (s *SkillService) UpdateIncidentStatus(incidentUUID string, status database.IncidentStatus) error {
	updates := map[string]interface{}{
		"status": status,
	}
	// Set completed_at timestamp when incident is completed or failed
	if status == database.IncidentStatusCompleted || status == database.IncidentStatusFailed {
		now := time.Now()
		updates["completed_at"] = &now
	}
	if err := s.db.Model(&database.Incident{}).Where("uuid = ?", incidentUUID).Updates(updates).Error; err != nil {
		return fmt.Errorf("failed to update incident status: %w", err)
	}
	return nil
}

// completeIncident moves an incident to its post-run status. Alert-sourced
// incidents transition to monitor status on completion, but only once every
// linked alert has resolved — otherwise the incident would falsely read as
// "being monitored" while an alert is still firing. Incidents held back here
// get promoted to monitor later by ResolveAlertTx when their last firing
// alert resolves. Failed investigations are never promoted — they should not
// enter the correlation candidate pool.
func (s *SkillService) completeIncident(incidentUUID string, status database.IncidentStatus, now time.Time) error {
	updates := map[string]interface{}{
		"status":       status,
		"completed_at": &now,
	}
	// effectiveStatus tracks what actually gets written to "status" so the
	// merge check after the transaction reflects the real outcome.
	effectiveStatus := status
	sourceKind := ""

	txErr := s.db.Transaction(func(tx *gorm.DB) error {
		var incident database.Incident
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("uuid = ?", incidentUUID).First(&incident).Error; err != nil {
			return err
		}
		sourceKind = incident.SourceKind

		if status == database.IncidentStatusCompleted && incident.SourceKind == database.IncidentSourceKindAlert {
			firingCount, err := countFiringAlerts(tx, incidentUUID)
			if err != nil {
				return err
			}
			if firingCount == 0 {
				settings, settingsErr := database.GetOrCreateGeneralSettings()
				if settingsErr != nil || settings == nil {
					slog.Warn("completeIncident: could not load settings, using default window", "err", settingsErr)
					settings = &database.GeneralSettings{}
				}
				window := settings.GetAlertMonitorWindow()
				monitorUntil := now.Add(window)
				updates["status"] = database.IncidentStatusMonitor
				updates["monitor_until"] = &monitorUntil
				effectiveStatus = database.IncidentStatusMonitor
			}
		}

		return tx.Model(&database.Incident{}).Where("uuid = ?", incidentUUID).Updates(updates).Error
	})
	if txErr != nil {
		return fmt.Errorf("failed to update incident: %w", txErr)
	}

	// Post-investigation merge pass: for alert-sourced incidents that
	// finished successfully, ask the merger whether this investigation's
	// root cause matches an earlier investigated incident. Detached and
	// best-effort — the merger itself is flag-gated and fail-open.
	if sourceKind == database.IncidentSourceKindAlert &&
		(effectiveStatus == database.IncidentStatusCompleted ||
			effectiveStatus == database.IncidentStatusMonitor) && s.incidentMerger != nil {
		merger := s.incidentMerger
		go func() {
			if err := merger.EvaluateAndMerge(context.Background(), incidentUUID); err != nil {
				slog.Warn("post-investigation merge pass failed", "incident", incidentUUID, "err", err)
			}
		}()
	}

	return nil
}

// GetIncident retrieves an incident by UUID
func (s *SkillService) GetIncident(incidentUUID string) (*database.Incident, error) {
	var incident database.Incident
	if err := s.db.Where("uuid = ?", incidentUUID).First(&incident).Error; err != nil {
		return nil, fmt.Errorf("incident not found: %w", err)
	}
	return &incident, nil
}

// SubagentSummaryInput contains the outcome of a subagent execution for context management
type SubagentSummaryInput struct {
	SkillName     string
	Success       bool
	Output        string   // Final output from the subagent
	FullLog       string   // Complete reasoning log (for database storage)
	ErrorMessages []string // Error messages if failed
	TokensUsed    int
}

// SummarizeSubagentForContext creates a concise summary for the incident manager's context
// This implements failure isolation - failed attempts don't pollute the main context
func SummarizeSubagentForContext(result *SubagentSummaryInput) string {
	if result.Success {
		// For successful runs, include just the final output (not full reasoning)
		return fmt.Sprintf(`
=== Subagent [%s] Result ===
Status: SUCCESS
Output:
%s
=== End [%s] ===
`, result.SkillName, result.Output, result.SkillName)
	}

	// For failed runs, provide minimal context to avoid polluting the LLM's context
	// The incident manager should try a different approach, not retry the same thing
	errorSummary := "Unknown error"
	if len(result.ErrorMessages) > 0 {
		// Take just the first error message, truncated
		errorSummary = result.ErrorMessages[0]
		runes := []rune(errorSummary)
		if len(runes) > 200 {
			errorSummary = string(runes[:200]) + "..."
		}
	}

	return fmt.Sprintf(`
=== Subagent [%s] Result ===
Status: FAILED
Error: %s
Note: The full reasoning log is stored but not shown here to keep context clean.
      Consider trying a different approach or skill.
=== End [%s] ===
`, result.SkillName, errorSummary, result.SkillName)
}
