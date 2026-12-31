package database

import (
	"fmt"
	"log/slog"

	"gorm.io/gorm"
)

// preMigrateSSHHostKeys runs once, before AutoMigrate creates ssh_host_keys.
// Until then ssh_known_hosts_policy had no effect and no key was stored, so
// "strict" would now refuse every host of an existing connector. Such a
// connector moves to "auto_add": it stores the keys on the next connection
// and refuses changed ones. The operator can choose "strict" again after that.
func preMigrateSSHHostKeys(db *gorm.DB) error {
	m := db.Migrator()
	if m.HasTable(&SSHHostKey{}) || !m.HasTable(&ToolType{}) || !m.HasTable(&ToolInstance{}) {
		return nil
	}
	var rows []ToolInstance
	err := db.Select("id", "name", "settings").
		Where("tool_type_id IN (SELECT id FROM tool_types WHERE name = 'ssh')").
		Find(&rows).Error
	if err != nil {
		return fmt.Errorf("read ssh tool instances: %w", err)
	}
	for _, row := range rows {
		if row.Settings["ssh_known_hosts_policy"] != "strict" {
			continue
		}
		row.Settings["ssh_known_hosts_policy"] = "auto_add"
		if err := db.Model(&ToolInstance{}).Where("id = ?", row.ID).Update("settings", row.Settings).Error; err != nil {
			return fmt.Errorf("update ssh tool instance %d: %w", row.ID, err)
		}
		slog.Warn("ssh_known_hosts_policy was \"strict\" but had no effect until this version; set to \"auto_add\" so that the host keys are stored on the next connection. Choose \"strict\" again after that",
			"tool_instance", row.Name)
	}
	return nil
}
