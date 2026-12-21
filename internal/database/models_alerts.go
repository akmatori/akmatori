package database

import "time"

// Alert represents a normalized alert attached to an incident.
// Each firing alert creates one row; when the alert resolves, ResolvedAt is set.
type Alert struct {
	UUID              string      `gorm:"primaryKey;size:36;not null" json:"uuid"`
	IncidentUUID      string      `gorm:"size:36;not null;index" json:"incident_uuid"`
	Status            AlertStatus `gorm:"size:16;not null;default:'firing'" json:"status"`
	Fingerprint       string      `gorm:"size:32;index" json:"fingerprint"`
	SourceUUID        string      `gorm:"size:36;index" json:"source_uuid"`
	SourceFingerprint string      `gorm:"size:255" json:"source_fingerprint"`
	AlertName         string      `gorm:"size:255" json:"alert_name"`
	TargetHost        string      `gorm:"size:255" json:"target_host"`
	FiredAt           time.Time   `json:"fired_at"`
	ResolvedAt        *time.Time  `json:"resolved_at,omitempty"`
	// ResolvedBy says who resolved the alert, stamped in the same UPDATE as
	// ResolvedAt: source (the monitoring system sent a resolve), operator
	// (manual resolve or close), sweep (monitor or stale close) or migration
	// (a false row retired at startup). Empty on
	// rows resolved before the column existed: unknown. The post-incident
	// memory pass reads it: an alert a sweep resolved was not seen to recover.
	ResolvedBy string `gorm:"size:16" json:"resolved_by,omitempty"`
	RawPayload JSONB  `gorm:"type:jsonb" json:"raw_payload"`

	// EventUUID is the events row that created this alert. Empty for rows
	// created before the events table existed and not yet backfilled.
	EventUUID string `gorm:"size:36;index" json:"event_uuid,omitempty"`

	// LastSeenAt is the last time the alerting system re-sent this alert while
	// it was still firing. Sources that keep a stable source_fingerprint across
	// re-sends (Alertmanager and friends) hit the uniq_firing_alert partial
	// index on every repeat, so the insert is dropped and no new row appears —
	// without this column a continuously firing alert is indistinguishable from
	// one that stopped days ago. Both insert paths (InsertFiringAlert,
	// LinkAlertToIncident) bump it on the conflict branch. Nil means the alert
	// was never re-sent, in which case FiredAt is the last activity.
	LastSeenAt *time.Time `gorm:"index" json:"last_seen_at,omitempty"`

	// Correlation fields: set when this alert is linked to an existing incident.
	Correlated            bool     `gorm:"default:false" json:"correlated"`
	CorrelationConfidence *float64 `json:"correlation_confidence,omitempty"`
	CorrelationReasoning  string   `gorm:"type:text" json:"correlation_reasoning,omitempty"`
	CorrelationDecision   string   `gorm:"size:16;index" json:"correlation_decision,omitempty"`

	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (Alert) TableName() string {
	return "alerts"
}

// ========== Alert Source Models ==========

// AlertSourceType represents a type of alert source (e.g., Alertmanager, PagerDuty)
type AlertSourceType struct {
	ID                   uint      `gorm:"primaryKey" json:"id"`
	Name                 string    `gorm:"uniqueIndex;size:64;not null" json:"name"` // snake_case: "alertmanager", "pagerduty"
	DisplayName          string    `gorm:"size:128;not null" json:"display_name"`    // Human-friendly: "Prometheus Alertmanager"
	Description          string    `gorm:"type:text" json:"description"`
	DefaultFieldMappings JSONB     `gorm:"type:jsonb" json:"default_field_mappings"` // Default field mappings for this source
	WebhookSecretHeader  string    `gorm:"size:128" json:"webhook_secret_header"`    // e.g., "X-Alertmanager-Secret"
	Deprecated           bool      `gorm:"default:false" json:"deprecated"`          // Hidden from UI/pickers; retained for migrated rows
	CreatedAt            time.Time `json:"created_at"`
	UpdatedAt            time.Time `json:"updated_at"`

	// Relationships
	Instances []AlertSourceInstance `gorm:"foreignKey:AlertSourceTypeID" json:"instances,omitempty"`
}

func (AlertSourceType) TableName() string {
	return "alert_source_types"
}

// AlertSourceInstance represents a configured instance of an alert source
type AlertSourceInstance struct {
	ID                    uint      `gorm:"primaryKey" json:"id"`
	UUID                  string    `gorm:"uniqueIndex;size:36;not null" json:"uuid"` // UUID for webhook URL
	AlertSourceTypeID     uint      `gorm:"not null;index" json:"alert_source_type_id"`
	Name                  string    `gorm:"uniqueIndex;size:128;not null" json:"name"` // User-friendly name
	Description           string    `gorm:"type:text" json:"description"`
	WebhookSecret         string    `gorm:"type:text" json:"webhook_secret"`      // Instance-specific secret
	FieldMappings         JSONB     `gorm:"type:jsonb" json:"field_mappings"`     // Override default mappings
	Settings              JSONB     `gorm:"type:jsonb" json:"settings"`           // Additional instance settings
	NotificationChannelID *uint     `gorm:"index" json:"notification_channel_id"` // Optional FK to channels.id; nil falls back to provider default
	Enabled               bool      `gorm:"default:true" json:"enabled"`
	ConnectorID           *uint     `gorm:"index" json:"connector_id,omitempty"` // owning Connector; nil until reconciled
	CreatedAt             time.Time `json:"created_at"`
	UpdatedAt             time.Time `json:"updated_at"`

	// Relationships
	AlertSourceType     AlertSourceType `gorm:"foreignKey:AlertSourceTypeID" json:"alert_source_type,omitempty"`
	NotificationChannel *Channel        `gorm:"foreignKey:NotificationChannelID" json:"notification_channel,omitempty"`
}

func (AlertSourceInstance) TableName() string {
	return "alert_source_instances"
}

// GetWebhookURL returns the webhook URL for this instance
func (a *AlertSourceInstance) GetWebhookURL(baseURL string) string {
	return baseURL + "/webhook/alert/" + a.UUID
}

// AlertSeverity represents normalized severity levels (used in incident context)
type AlertSeverity string

const (
	AlertSeverityCritical AlertSeverity = "critical"
	AlertSeverityHigh     AlertSeverity = "high"
	AlertSeverityWarning  AlertSeverity = "warning"
	AlertSeverityInfo     AlertSeverity = "info"
)

// AlertStatus represents normalized alert status
type AlertStatus string

const (
	AlertStatusFiring   AlertStatus = "firing"
	AlertStatusResolved AlertStatus = "resolved"
)

// Who resolved an alert (Alert.ResolvedBy).
const (
	AlertResolvedBySource   = "source"
	AlertResolvedByOperator = "operator"
	AlertResolvedBySweep    = "sweep"
	// AlertResolvedByMigration marks a false row that a startup migration retired.
	AlertResolvedByMigration = "migration"
)

// GetSeverityEmoji returns an emoji for the alert severity
func GetSeverityEmoji(severity AlertSeverity) string {
	switch severity {
	case AlertSeverityCritical:
		return ":red_circle:"
	case AlertSeverityHigh:
		return ":large_orange_circle:"
	case AlertSeverityWarning:
		return ":large_yellow_circle:"
	case AlertSeverityInfo:
		return ":large_blue_circle:"
	default:
		return ":white_circle:"
	}
}
