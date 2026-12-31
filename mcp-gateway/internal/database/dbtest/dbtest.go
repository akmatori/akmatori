// Package dbtest gives tests a database with connectors in it. Only tests
// import it.
package dbtest

import (
	"strings"
	"testing"

	"github.com/akmatori/mcp-gateway/internal/database"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Open puts an empty in-memory database behind database.DB until the test ends.
func Open(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	if err := db.AutoMigrate(&database.ToolType{}, &database.ToolInstance{}, &database.ProxySettings{}); err != nil {
		t.Fatalf("migrate test database: %v", err)
	}
	prev := database.DB
	database.DB = db
	t.Cleanup(func() {
		database.DB = prev
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	return db
}

// AddConnector stores an enabled connector. Its display name is the logical
// name in capitals.
func AddConnector(t *testing.T, db *gorm.DB, toolType, logicalName string, settings database.JSONB) {
	t.Helper()
	tt := database.ToolType{Name: toolType}
	if err := db.Where("name = ?", toolType).FirstOrCreate(&tt).Error; err != nil {
		t.Fatalf("create tool type %s: %v", toolType, err)
	}
	instance := database.ToolInstance{
		ToolTypeID:  tt.ID,
		Name:        strings.ToUpper(logicalName),
		LogicalName: logicalName,
		Settings:    settings,
		Enabled:     true,
	}
	if err := db.Create(&instance).Error; err != nil {
		t.Fatalf("create connector %s: %v", logicalName, err)
	}
}

// SetSettings replaces the stored settings of a connector, like a save in the
// settings form.
func SetSettings(t *testing.T, db *gorm.DB, logicalName string, settings database.JSONB) {
	t.Helper()
	res := db.Model(&database.ToolInstance{}).Where("logical_name = ?", logicalName).Update("settings", settings)
	if res.Error != nil || res.RowsAffected != 1 {
		t.Fatalf("update connector %s: %d rows, %v", logicalName, res.RowsAffected, res.Error)
	}
}
