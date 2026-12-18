package database

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"testing"
)

func TestRedactToolSettings(t *testing.T) {
	stored := JSONB{
		"zabbix_url":   "https://zbx.example.com",
		"zabbix_token": "real-token",
		"pg_password":  "",
		"k8s_token":    nil,
		"ssh_keys": []interface{}{
			map[string]interface{}{"id": "k1", "name": "default", "private_key": "PEM", "is_default": true},
		},
	}

	got := RedactToolSettings(stored, nil)

	if got["zabbix_url"] != "https://zbx.example.com" {
		t.Errorf("non-secret changed: %v", got["zabbix_url"])
	}
	if got["zabbix_token"] != ToolSecretMask {
		t.Errorf("zabbix_token = %v, want mask", got["zabbix_token"])
	}
	if got["pg_password"] != "" {
		t.Errorf("empty secret must stay empty, got %v", got["pg_password"])
	}
	if got["k8s_token"] != nil {
		t.Errorf("nil secret must stay nil, got %v", got["k8s_token"])
	}
	keys := got["ssh_keys"].([]interface{})
	key := keys[0].(map[string]interface{})
	if _, ok := key["private_key"]; ok {
		t.Error("private_key must be stripped")
	}
	if key["name"] != "default" || key["id"] != "k1" {
		t.Errorf("ssh key metadata lost: %v", key)
	}

	// The input must not be mutated.
	if stored["zabbix_token"] != "real-token" {
		t.Error("input secret was mutated")
	}
	if stored["ssh_keys"].([]interface{})[0].(map[string]interface{})["private_key"] != "PEM" {
		t.Error("input private_key was mutated")
	}

	if RedactToolSettings(nil, nil) != nil {
		t.Error("nil settings must stay nil")
	}
}

func TestRestoreToolSecretSettings(t *testing.T) {
	stored := JSONB{"zabbix_token": "real-token", "zabbix_password": "pw"}

	tests := []struct {
		name     string
		incoming JSONB
		want     JSONB
	}{
		{"mask keeps stored", JSONB{"zabbix_token": ToolSecretMask, "zabbix_password": ToolSecretMask},
			JSONB{"zabbix_token": "real-token", "zabbix_password": "pw"}},
		{"omitted keeps stored", JSONB{}, JSONB{"zabbix_token": "real-token", "zabbix_password": "pw"}},
		{"new value wins", JSONB{"zabbix_token": "new"}, JSONB{"zabbix_token": "new", "zabbix_password": "pw"}},
		{"empty clears", JSONB{"zabbix_token": ""}, JSONB{"zabbix_token": "", "zabbix_password": "pw"}},
		{"mask without stored is dropped", JSONB{"pg_password": ToolSecretMask},
			JSONB{"zabbix_token": "real-token", "zabbix_password": "pw"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			RestoreToolSecretSettings(tt.incoming, stored, nil)
			if len(tt.incoming) != len(tt.want) {
				t.Fatalf("got %v, want %v", tt.incoming, tt.want)
			}
			for k, v := range tt.want {
				if tt.incoming[k] != v {
					t.Errorf("%s = %v, want %v", k, tt.incoming[k], v)
				}
			}
		})
	}
}

// TestToolSecretSettingKeys_MatchGatewaySchemas keeps toolSecretSettingKeys
// in sync with the properties marked Secret in the MCP gateway schemas. The
// gateway is a separate Go module, so the schema file is scanned as text.
func TestToolSecretSettingKeys_MatchGatewaySchemas(t *testing.T) {
	path := filepath.Join("..", "..", "mcp-gateway", "internal", "tools", "schemas.go")
	f, err := os.Open(path)
	if err != nil {
		t.Skipf("gateway schemas not available: %v", err)
	}
	defer f.Close()

	keyRe := regexp.MustCompile(`^\s*"([a-z0-9_]+)":\s*\{`)
	secretRe := regexp.MustCompile(`^\s*Secret:\s*true`)

	schemaSecrets := map[string]struct{}{}
	lastKey := ""
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if m := keyRe.FindStringSubmatch(line); m != nil {
			lastKey = m[1]
			continue
		}
		if secretRe.MatchString(line) && lastKey != "" {
			schemaSecrets[lastKey] = struct{}{}
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan schemas.go: %v", err)
	}
	// private_key is nested under ssh_keys and stripped by redactSSHKeys.
	delete(schemaSecrets, "private_key")

	var missing, extra []string
	for k := range schemaSecrets {
		if !IsToolSecretSetting(k) {
			missing = append(missing, k)
		}
	}
	for k := range toolSecretSettingKeys {
		if _, ok := schemaSecrets[k]; !ok {
			extra = append(extra, k)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	if len(missing) > 0 {
		t.Errorf("secret settings in gateway schemas but not in toolSecretSettingKeys: %v", missing)
	}
	if len(extra) > 0 {
		t.Errorf("toolSecretSettingKeys entries not marked Secret in gateway schemas: %v", extra)
	}
}

// HTTP connector tool types name their own auth fields and mark them secret
// in the stored schema; redact and restore must honour that.
func TestToolSecrets_SchemaMarkedFields(t *testing.T) {
	schema := JSONB{"properties": map[string]interface{}{
		"base_url":  map[string]interface{}{"type": "string"},
		"api_token": map[string]interface{}{"type": "string", "secret": true},
		"password":  map[string]interface{}{"type": "string", "secret": true},
		"username":  map[string]interface{}{"type": "string", "secret": false},
	}}
	stored := JSONB{"base_url": "https://api.example.com", "api_token": "tok-1", "password": "pw-1", "username": "bot"}

	got := RedactToolSettings(stored, schema)
	if got["api_token"] != ToolSecretMask || got["password"] != ToolSecretMask {
		t.Errorf("schema secrets not masked: %v", got)
	}
	if got["base_url"] != "https://api.example.com" || got["username"] != "bot" {
		t.Errorf("non-secrets changed: %v", got)
	}

	incoming := JSONB{"base_url": "https://api.example.com", "api_token": ToolSecretMask, "username": "bot"}
	RestoreToolSecretSettings(incoming, stored, schema)
	if incoming["api_token"] != "tok-1" || incoming["password"] != "pw-1" {
		t.Errorf("schema secrets not restored: %v", incoming)
	}

	// Without the schema the same fields are not known as secrets.
	if RedactToolSettings(stored, nil)["api_token"] != "tok-1" {
		t.Error("expected the built-in list alone not to know api_token")
	}
	// A malformed schema falls back to the built-in list.
	if !IsToolSecretSettingFor(JSONB{"properties": "x"}, "zabbix_token") || IsToolSecretSettingFor(JSONB{"properties": "x"}, "zabbix_url") {
		t.Error("malformed schema must use the built-in list")
	}
}

// After an auth change (token field renamed, basic → bearer) the old field
// stays in the row but leaves the schema: it must stay masked and kept.
func TestToolSecrets_UndeclaredKeysOfSchemaTypeAreSecret(t *testing.T) {
	schema := JSONB{"properties": map[string]interface{}{
		"base_url":  map[string]interface{}{"type": "string"},
		"new_token": map[string]interface{}{"type": "string", "secret": true},
	}}
	stored := JSONB{"base_url": "https://api.example.com", "new_token": "tok-2", "old_token": "tok-1", "password": "pw"}

	got := RedactToolSettings(stored, schema)
	for _, k := range []string{"new_token", "old_token", "password"} {
		if got[k] != ToolSecretMask {
			t.Errorf("%s = %v, want mask", k, got[k])
		}
	}
	if got["base_url"] != "https://api.example.com" {
		t.Errorf("declared public field changed: %v", got["base_url"])
	}

	incoming := JSONB{"base_url": "https://api.example.com", "new_token": ToolSecretMask, "old_token": ToolSecretMask}
	RestoreToolSecretSettings(incoming, stored, schema)
	if incoming["new_token"] != "tok-2" || incoming["old_token"] != "tok-1" || incoming["password"] != "pw" {
		t.Errorf("undeclared secrets not restored: %v", incoming)
	}
}

func TestToolSecrets_LegacySSHPrivateKey(t *testing.T) {
	got := RedactToolSettings(JSONB{"ssh_private_key": "PEM", "ssh_hosts": []interface{}{}}, nil)
	if got["ssh_private_key"] != ToolSecretMask {
		t.Errorf("legacy ssh_private_key = %v, want mask", got["ssh_private_key"])
	}
}

// On create nothing is stored: a mask copied from a response is dropped.
func TestRestoreToolSecretSettings_CreateDropsMask(t *testing.T) {
	incoming := JSONB{"zabbix_url": "https://zbx", "zabbix_token": ToolSecretMask}
	RestoreToolSecretSettings(incoming, nil, nil)
	if _, ok := incoming["zabbix_token"]; ok || incoming["zabbix_url"] != "https://zbx" {
		t.Errorf("got %v", incoming)
	}
}

// A name in secret_fields is secret even when properties declare it public.
func TestToolSecrets_SecretFieldsListIsSticky(t *testing.T) {
	schema := JSONB{
		"properties": map[string]interface{}{
			"old_token": map[string]interface{}{"type": "string"},
			"base_url":  map[string]interface{}{"type": "string"},
		},
		ToolSchemaSecretFieldsKey: []interface{}{"old_token"},
	}
	got := RedactToolSettings(JSONB{"old_token": "tok", "base_url": "https://a"}, schema)
	if got["old_token"] != ToolSecretMask || got["base_url"] != "https://a" {
		t.Errorf("got %v", got)
	}
}

// In a type with a stored schema a public field shows only scalars: a list
// or object (such as an old SSH key list) is masked and kept like a secret.
func TestToolSecrets_NonScalarUnderPublicFieldOfSchemaType(t *testing.T) {
	schema := JSONB{"properties": map[string]interface{}{
		"ssh_keys": map[string]interface{}{"type": "string"},
		"enabled":  map[string]interface{}{"type": "boolean"},
		"port":     map[string]interface{}{"type": "number"},
	}}
	keys := []interface{}{map[string]interface{}{"id": "k1", "private_key": "PEM"}}
	stored := JSONB{"ssh_keys": keys, "enabled": true, "port": float64(8080)}

	got := RedactToolSettings(stored, schema)
	if got["ssh_keys"] != ToolSecretMask {
		t.Errorf("ssh_keys = %v, want the mask", got["ssh_keys"])
	}
	if got["enabled"] != true || got["port"] != float64(8080) {
		t.Errorf("scalars changed: %v", got)
	}

	for _, incoming := range []JSONB{{"port": float64(1)}, {"ssh_keys": ToolSecretMask}} {
		RestoreToolSecretSettings(incoming, stored, schema)
		if _, ok := incoming["ssh_keys"].([]interface{}); !ok {
			t.Errorf("list not kept: %v", incoming)
		}
	}
	cleared := JSONB{"ssh_keys": ""}
	RestoreToolSecretSettings(cleared, stored, schema)
	if cleared["ssh_keys"] != "" {
		t.Errorf("clearing: %v", cleared)
	}
	replaced := JSONB{"ssh_keys": "https://a"}
	RestoreToolSecretSettings(replaced, stored, schema)
	if replaced["ssh_keys"] != "https://a" {
		t.Errorf("new string: %v", replaced)
	}
}

// In a type with a stored schema a mask in any field restores the stored
// value, or is dropped when nothing is stored.
func TestRestoreToolSecretSettings_MaskInPublicFieldOfSchemaType(t *testing.T) {
	schema := JSONB{"properties": map[string]interface{}{
		"base_url": map[string]interface{}{"type": "string"},
		"region":   map[string]interface{}{"type": "string"},
	}}
	incoming := JSONB{"base_url": ToolSecretMask, "region": ToolSecretMask}
	RestoreToolSecretSettings(incoming, JSONB{"base_url": "https://a"}, schema)
	if incoming["base_url"] != "https://a" {
		t.Errorf("base_url = %v", incoming["base_url"])
	}
	if _, ok := incoming["region"]; ok {
		t.Errorf("mask stored: %v", incoming)
	}
}

// Built-in types keep their behaviour: lists pass through, ssh_keys entries
// only lose private_key, and a mask in a public field is not special.
func TestToolSecrets_BuiltInTypesUnchanged(t *testing.T) {
	hosts := []interface{}{map[string]interface{}{"hostname": "h1"}}
	stored := JSONB{
		"ssh_hosts": hosts,
		"ssh_keys":  []interface{}{map[string]interface{}{"id": "k1", "private_key": "PEM"}},
	}
	got := RedactToolSettings(stored, nil)
	if h, ok := got["ssh_hosts"].([]interface{}); !ok || len(h) != 1 {
		t.Errorf("ssh_hosts = %v", got["ssh_hosts"])
	}
	keys, _ := got["ssh_keys"].([]interface{})
	if len(keys) != 1 || keys[0].(map[string]interface{})["private_key"] != nil || keys[0].(map[string]interface{})["id"] != "k1" {
		t.Errorf("ssh_keys = %v", got["ssh_keys"])
	}

	incoming := JSONB{"zabbix_url": ToolSecretMask}
	RestoreToolSecretSettings(incoming, JSONB{"zabbix_url": "https://zbx", "ssh_hosts": hosts}, nil)
	if incoming["zabbix_url"] != ToolSecretMask {
		t.Errorf("zabbix_url = %v", incoming["zabbix_url"])
	}
	if _, ok := incoming["ssh_hosts"]; ok {
		t.Errorf("omitted public list restored: %v", incoming)
	}
}
