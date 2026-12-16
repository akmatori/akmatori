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
// only the built-in keys; use IsToolSecretSettingFor when the tool type is
// known.
func IsToolSecretSetting(key string) bool {
	_, ok := toolSecretSettingKeys[key]
	return ok
}

// legacyToolSecretSettingKeys are secret keys of retired built-in schemas
// that old rows can still hold (the SSH tool kept one PEM in
// ssh_private_key before ssh_keys). The gateway schemas no longer name them.
var legacyToolSecretSettingKeys = map[string]struct{}{
	"ssh_private_key": {},
}

// toolSecretPolicy decides which top-level settings keys of one tool type
// hold credentials. Built-in types store no schema: the fixed key lists
// apply. A type with a stored schema (HTTP connectors) declares its fields;
// there every key the schema does not declare as a public field is secret,
// so an auth field left behind by an earlier auth method or token field name
// stays masked.
type toolSecretPolicy struct {
	declared map[string]bool // schema property -> its "secret" flag
}

func newToolSecretPolicy(schema JSONB) toolSecretPolicy {
	p := toolSecretPolicy{declared: map[string]bool{}}
	props, _ := schema["properties"].(map[string]interface{})
	for name, raw := range props {
		prop, _ := raw.(map[string]interface{})
		secret, _ := prop["secret"].(bool)
		p.declared[name] = secret
	}
	return p
}

func (p toolSecretPolicy) isSecret(key string) bool {
	if _, ok := toolSecretSettingKeys[key]; ok {
		return true
	}
	if _, ok := legacyToolSecretSettingKeys[key]; ok {
		return true
	}
	if secret, ok := p.declared[key]; ok {
		return secret
	}
	return len(p.declared) > 0
}

// IsToolSecretSettingFor reports whether key holds a credential for a tool
// type with this settings schema (see toolSecretPolicy).
func IsToolSecretSettingFor(schema JSONB, key string) bool {
	return newToolSecretPolicy(schema).isSecret(key)
}

// managesSSHKeys reports whether "ssh_keys" is the key list kept by the SSH
// key endpoints. In a type with a stored schema it is a field like any other:
// a connector can use the name for its own token.
func (p toolSecretPolicy) managesSSHKeys() bool {
	return len(p.declared) == 0
}

// ManagesSSHKeys reports whether the SSH key endpoints own the "ssh_keys"
// setting of a tool type with this settings schema (see toolSecretPolicy).
func ManagesSSHKeys(schema JSONB) bool {
	return newToolSecretPolicy(schema).managesSSHKeys()
}

// RedactToolSettings returns a copy of settings that is safe to return over
// the API: each managed ssh_keys entry loses its private_key, and every non-empty
// secret setting is replaced with ToolSecretMask. Empty secrets stay empty so
// the UI can still tell "not configured" apart from "configured". schema is
// the tool type's settings schema (see toolSecretPolicy). The input is never
// mutated (it may be shared with a cached or preloaded row).
func RedactToolSettings(settings, schema JSONB) JSONB {
	if settings == nil {
		return nil
	}
	policy := newToolSecretPolicy(schema)
	out := make(JSONB, len(settings))
	for k, v := range settings {
		switch {
		case k == "ssh_keys" && policy.managesSSHKeys():
			out[k] = redactSSHKeys(v)
		case policy.isSecret(k):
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
// toolSecretPolicy). stored may be nil (create): a mask is then dropped.
// incoming is modified in place.
func RestoreToolSecretSettings(incoming, stored, schema JSONB) {
	if incoming == nil {
		return
	}
	policy := newToolSecretPolicy(schema)
	keys := make(map[string]struct{}, len(incoming)+len(stored))
	for k := range incoming {
		keys[k] = struct{}{}
	}
	for k := range stored {
		keys[k] = struct{}{}
	}
	for key := range keys {
		// Managed ssh_keys are not a policy secret: UpdateToolInstance keeps them.
		if !policy.isSecret(key) {
			continue
		}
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
