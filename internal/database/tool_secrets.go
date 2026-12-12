package database

// ToolSecretMask is the placeholder the API returns in place of a stored tool
// secret. Sending it back on update (or omitting the key) keeps the stored
// value, so the UI can round-trip a settings object without ever seeing the
// plaintext secret.
const ToolSecretMask = "********"

// toolSecretSettingKeys names the top-level ToolInstance.Settings keys that
// hold credentials. It mirrors the properties marked `Secret: true` in
// mcp-gateway/internal/tools/schemas.go (a separate Go module, so it cannot be
// imported); TestToolSecretSettingKeys_MatchGatewaySchemas guards the drift.
// SSH private keys live nested under "ssh_keys" and are handled separately.
var toolSecretSettingKeys = map[string]struct{}{
	"zabbix_token":                {},
	"zabbix_password":             {},
	"vm_bearer_token":             {},
	"vm_password":                 {},
	"grafana_api_token":           {},
	"catchpoint_api_token":        {},
	"ch_password":                 {},
	"pg_password":                 {},
	"pagerduty_api_token":         {},
	"netbox_api_token":            {},
	"k8s_token":                   {},
	"jira_api_token":              {},
	"gitea_token":                 {},
	"github_token":                {},
	"gdrive_service_account_json": {},
	"git_token":                   {},
	"git_ssh_private_key":         {},
}

// IsToolSecretSetting reports whether a top-level tool settings key holds a
// credential that must never be returned over the API in plaintext. It knows
// only the built-in keys; use ToolSecretKeys when the tool type is known.
func IsToolSecretSetting(key string) bool {
	_, ok := toolSecretSettingKeys[key]
	return ok
}

// ToolSecretKeys returns the top-level settings keys that hold credentials for
// a tool type: the built-in keys plus every schema property marked
// `"secret": true`. HTTP connector types name their own auth fields (a token
// field, "password"), so the fixed list alone does not cover them.
func ToolSecretKeys(schema JSONB) map[string]struct{} {
	keys := make(map[string]struct{}, len(toolSecretSettingKeys))
	for k := range toolSecretSettingKeys {
		keys[k] = struct{}{}
	}
	props, _ := schema["properties"].(map[string]interface{})
	for name, raw := range props {
		prop, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		if secret, _ := prop["secret"].(bool); secret {
			keys[name] = struct{}{}
		}
	}
	return keys
}

// RedactToolSettings returns a copy of settings that is safe to return over
// the API: each ssh_keys entry loses its private_key, and every non-empty
// secret setting is replaced with ToolSecretMask. Empty secrets stay empty so
// the UI can still tell "not configured" apart from "configured". schema is
// the tool type's settings schema (see ToolSecretKeys). The input is never
// mutated (it may be shared with a cached or preloaded row).
func RedactToolSettings(settings, schema JSONB) JSONB {
	if settings == nil {
		return nil
	}
	secrets := ToolSecretKeys(schema)
	out := make(JSONB, len(settings))
	for k, v := range settings {
		_, secret := secrets[k]
		switch {
		case k == "ssh_keys":
			out[k] = redactSSHKeys(v)
		case secret:
			if s, ok := v.(string); (ok && s == "") || v == nil {
				out[k] = v
			} else {
				out[k] = ToolSecretMask
			}
		default:
			out[k] = v
		}
	}
	return out
}

// redactSSHKeys copies an ssh_keys value with private_key removed from each
// entry. Unknown shapes are dropped rather than passed through.
func redactSSHKeys(v interface{}) interface{} {
	keys, ok := v.([]interface{})
	if !ok {
		return []interface{}{}
	}
	out := make([]interface{}, 0, len(keys))
	for _, keyData := range keys {
		keyMap, ok := keyData.(map[string]interface{})
		if !ok {
			continue
		}
		clean := make(map[string]interface{}, len(keyMap))
		for k, val := range keyMap {
			if k == "private_key" {
				continue
			}
			clean[k] = val
		}
		out = append(out, clean)
	}
	return out
}

// RestoreToolSecretSettings fills in stored secrets on an incoming settings
// object before it replaces the stored one: a secret key that is omitted, or
// whose value is ToolSecretMask, keeps its stored value. An explicit empty
// string clears the secret. schema is the tool type's settings schema (see
// ToolSecretKeys). incoming is modified in place.
func RestoreToolSecretSettings(incoming, stored, schema JSONB) {
	if incoming == nil {
		return
	}
	for key := range ToolSecretKeys(schema) {
		newVal, present := incoming[key]
		storedVal, hasStored := stored[key]
		if present {
			if s, ok := newVal.(string); !ok || s != ToolSecretMask {
				continue
			}
			if !hasStored {
				// Placeholder sent with nothing stored: do not persist the mask.
				delete(incoming, key)
				continue
			}
		}
		if hasStored {
			incoming[key] = storedVal
		}
	}
}
