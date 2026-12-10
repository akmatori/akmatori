package zabbix

import "testing"

func TestApplyAuthSettings(t *testing.T) {
	tests := []struct {
		name         string
		settings     map[string]interface{}
		wantToken    string
		wantUsername string
		wantPassword string
	}{
		{
			name: "credentials saved by the connector form use zabbix_username",
			settings: map[string]interface{}{
				"auth_method":     "credentials",
				"zabbix_username": "monitor",
				"zabbix_password": "secret",
			},
			wantUsername: "monitor",
			wantPassword: "secret",
		},
		{
			name: "legacy zabbix_user key still works",
			settings: map[string]interface{}{
				"zabbix_user":     "legacy",
				"zabbix_password": "secret",
			},
			wantUsername: "legacy",
			wantPassword: "secret",
		},
		{
			name: "zabbix_username wins over the legacy key",
			settings: map[string]interface{}{
				"zabbix_username": "monitor",
				"zabbix_user":     "legacy",
			},
			wantUsername: "monitor",
		},
		{
			name: "empty zabbix_username falls back to the legacy key",
			settings: map[string]interface{}{
				"zabbix_username": "",
				"zabbix_user":     "legacy",
			},
			wantUsername: "legacy",
		},
		{
			name: "token wins over credentials",
			settings: map[string]interface{}{
				"zabbix_token":    "api-token",
				"zabbix_username": "monitor",
				"zabbix_password": "secret",
			},
			wantToken: "api-token",
		},
		{
			name:     "no auth settings leaves config empty",
			settings: map[string]interface{}{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &ZabbixConfig{}
			applyAuthSettings(cfg, tt.settings)
			if cfg.Token != tt.wantToken {
				t.Errorf("Token = %q, want %q", cfg.Token, tt.wantToken)
			}
			if cfg.Username != tt.wantUsername {
				t.Errorf("Username = %q, want %q", cfg.Username, tt.wantUsername)
			}
			if cfg.Password != tt.wantPassword {
				t.Errorf("Password = %q, want %q", cfg.Password, tt.wantPassword)
			}
		})
	}
}
