package database

import (
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestRunMigrations_SSHHostKeys(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	// An install from before the host key check.
	if err := db.AutoMigrate(&ToolType{}, &ToolInstance{}); err != nil {
		t.Fatal(err)
	}
	ssh, other := ToolType{Name: "ssh"}, ToolType{Name: "other"}
	for _, toolType := range []*ToolType{&ssh, &other} {
		if err := db.Create(toolType).Error; err != nil {
			t.Fatal(err)
		}
	}
	add := func(name string, typeID uint, settings JSONB) {
		t.Helper()
		if err := db.Create(&ToolInstance{ToolTypeID: typeID, Name: name, LogicalName: name, Settings: settings, Enabled: true}).Error; err != nil {
			t.Fatal(err)
		}
	}
	policy := func(name string) interface{} {
		t.Helper()
		var row ToolInstance
		if err := db.Where("name = ?", name).First(&row).Error; err != nil {
			t.Fatal(err)
		}
		if name == "strict" && row.Settings["ssh_command_timeout"] != float64(45) {
			t.Errorf("another setting changed: %v", row.Settings)
		}
		return row.Settings["ssh_known_hosts_policy"]
	}
	add("strict", ssh.ID, JSONB{"ssh_known_hosts_policy": "strict", "ssh_command_timeout": 45})
	add("ignore", ssh.ID, JSONB{"ssh_known_hosts_policy": "ignore"})
	add("unset", ssh.ID, JSONB{})
	add("no-settings", ssh.ID, nil)
	add("other", other.ID, JSONB{"ssh_known_hosts_policy": "strict"})

	if err := runMigrations(db); err != nil {
		t.Fatalf("runMigrations: %v", err)
	}
	if !db.Migrator().HasTable("ssh_host_keys") {
		t.Fatal("table ssh_host_keys is missing")
	}
	for name, want := range map[string]interface{}{"strict": "auto_add", "ignore": "ignore", "unset": nil, "no-settings": nil, "other": "strict"} {
		if got := policy(name); got != want {
			t.Errorf("%s: policy = %v, want %v", name, got, want)
		}
	}

	// Only once: a later choice of "strict" stays.
	if err := db.Model(&ToolInstance{}).Where("name = ?", "strict").
		Update("settings", JSONB{"ssh_known_hosts_policy": "strict", "ssh_command_timeout": 45}).Error; err != nil {
		t.Fatal(err)
	}
	if err := runMigrations(db); err != nil {
		t.Fatalf("runMigrations rerun: %v", err)
	}
	if got := policy("strict"); got != "strict" {
		t.Errorf("second start changed the policy to %v", got)
	}
}
