package database

import (
	"context"
	"time"

	"gorm.io/gorm/clause"
)

// SSHHostKey mirrors the main API's SSHHostKey (internal/database/models_skills.go):
// the key of one SSH server as one tool instance knows it. The rows go away
// with the tool instance (ON DELETE CASCADE).
type SSHHostKey struct {
	ID             uint   `gorm:"primaryKey"`
	ToolInstanceID uint   `gorm:"not null;uniqueIndex:uniq_ssh_host_key"`
	Host           string `gorm:"type:text;not null;uniqueIndex:uniq_ssh_host_key"`
	KeyType        string `gorm:"size:64;not null"`
	Fingerprint    string `gorm:"size:64;not null"`
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

func (SSHHostKey) TableName() string {
	return "ssh_host_keys"
}

// GetSSHHostKey returns the stored key of a host, or nil when there is none.
func GetSSHHostKey(ctx context.Context, toolInstanceID uint, host string) (*SSHHostKey, error) {
	var rows []SSHHostKey
	err := DB.WithContext(ctx).
		Where("tool_instance_id = ? AND host = ?", toolInstanceID, host).
		Limit(1).Find(&rows).Error
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

// AddSSHHostKey stores the key of a new host. A key that is already stored
// stays. It returns the stored key, which can be the one of another caller.
func AddSSHHostKey(ctx context.Context, key SSHHostKey) (*SSHHostKey, error) {
	if err := DB.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&key).Error; err != nil {
		return nil, err
	}
	var stored SSHHostKey
	err := DB.WithContext(ctx).
		Where("tool_instance_id = ? AND host = ?", key.ToolInstanceID, key.Host).
		First(&stored).Error
	if err != nil {
		return nil, err
	}
	return &stored, nil
}

// ReplaceSSHHostKey stores the key of a host in place of an earlier one.
func ReplaceSSHHostKey(ctx context.Context, key SSHHostKey) error {
	return DB.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "tool_instance_id"}, {Name: "host"}},
		DoUpdates: clause.AssignmentColumns([]string{"key_type", "fingerprint", "updated_at"}),
	}).Create(&key).Error
}
