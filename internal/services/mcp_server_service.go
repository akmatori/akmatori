package services

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/akmatori/akmatori/internal/database"
	"gorm.io/gorm"
)

// Errors the MCP server handlers map to HTTP status codes.
var (
	ErrMCPServerNotFound = errors.New("MCP server config not found")
	ErrMCPServerConflict = errors.New("already exists")
)

// MCPAuthPatch describes a change to an MCP server's auth_config.
//   - Clear: remove auth entirely (JSON null)
//   - Value: the new auth config. When its type equals the stored type, a
//     secret field that is missing or empty keeps the stored secret, so the
//     UI can edit the header name without re-entering the token. OAuth
//     tokens are kept the same way.
type MCPAuthPatch struct {
	Clear bool
	Value database.JSONB
}

// MCPServerPatch is a partial update. Nil fields stay unchanged.
type MCPServerPatch struct {
	Name            *string
	Transport       *string
	URL             *string
	NamespacePrefix *string
	Auth            *MCPAuthPatch
	DisabledTools   *[]string
	Enabled         *bool
}

// MCPMaskedSecret replaces secret values in API responses. Sending it back
// on update keeps the stored secret.
const MCPMaskedSecret = "********"

// mcpSecretFields are the auth_config keys that hold secrets. They are
// never returned by the API and are kept on update when omitted.
var mcpSecretFields = []string{"token", "value", "access_token", "refresh_token", "client_secret"}

// oauthFlowFields are the OAuth auth_config keys that only the OAuth flow
// (sign-in, refresh, sign-out) writes. Tokens are bound to the
// authorization server that issued them, so an edit never sets these.
var oauthFlowFields = []string{
	"issuer", "token_endpoint", "redirect_uri", "resource", "client_registered",
	"access_token", "refresh_token", "token_type", "expires_at", "oauth_error",
}

// withoutOAuthFlowFields drops oauthFlowFields from a config that came from
// an operator (create, update), of any type: only the OAuth flow writes them.
func withoutOAuthFlowFields(cfg database.JSONB) database.JSONB {
	if cfg == nil {
		return cfg
	}
	next := database.JSONB{}
	for k, v := range cfg {
		next[k] = v
	}
	for _, k := range oauthFlowFields {
		delete(next, k)
	}
	return next
}

func isOAuthFlowField(k string) bool {
	for _, f := range oauthFlowFields {
		if f == k {
			return true
		}
	}
	return false
}

// withoutOAuthGrant drops the tokens of an OAuth config and keeps the
// client and its server binding.
func withoutOAuthGrant(cfg database.JSONB) database.JSONB {
	if cfg == nil || cfg["type"] != "oauth" {
		return cfg
	}
	next := database.JSONB{}
	for k, v := range cfg {
		next[k] = v
	}
	for _, k := range []string{"access_token", "refresh_token", "token_type", "expires_at", "oauth_error", "resource"} {
		delete(next, k)
	}
	return next
}

// withoutOAuthForMove is cfg for a server whose URL changed. For OAuth it
// keeps the operator's settings (scope, a hand-entered client ID) but not
// the grant, the server binding, a dynamically registered client (the next
// sign-in registers again), or a client secret that this edit did not give.
func withoutOAuthForMove(cfg, prev database.JSONB, patch *MCPAuthPatch) database.JSONB {
	if cfg == nil || cfg["type"] != "oauth" {
		return cfg
	}
	next := database.JSONB{}
	for k, v := range cfg {
		if !isOAuthFlowField(k) {
			next[k] = v
		}
	}
	if reg, _ := prev["client_registered"].(bool); reg && prev["client_id"] == next["client_id"] {
		delete(next, "client_id")
		delete(next, "client_secret")
		delete(next, "token_endpoint_auth_method")
	}
	given := false
	if patch != nil && patch.Value != nil {
		if sec, ok := patch.Value["client_secret"].(string); ok && sec != "" && sec != MCPMaskedSecret {
			given = true
		}
	}
	if !given {
		delete(next, "client_secret")
	}
	return next
}

// oauthClientChanged reports whether an OAuth patch sets another client ID
// or a new client secret.
func oauthClientChanged(stored, patch database.JSONB) bool {
	if v, ok := patch["client_id"]; ok {
		id, isStr := v.(string)
		if old, _ := stored["client_id"].(string); !isStr || id != old {
			return true
		}
	}
	if sec, ok := patch["client_secret"].(string); ok && sec != "" && sec != MCPMaskedSecret {
		if old, _ := stored["client_secret"].(string); sec != old {
			return true
		}
	}
	return false
}

// IsMCPSecretField reports whether an auth_config key holds a secret.
func IsMCPSecretField(key string) bool {
	// Any letter case: the gateway's JSON decoder matches keys without case.
	for _, f := range mcpSecretFields {
		if strings.EqualFold(f, key) {
			return true
		}
	}
	return false
}

// MCPServerService manages remote MCP server configs and keeps, for each of
// them, a managed tool type (named as the namespace prefix, kind "mcp") and
// one tool instance. Skills, cron jobs and the per-run allowlist bind that
// tool instance, so the gateway authorizes MCP tools exactly like built-in
// tools.
type MCPServerService struct {
	db *gorm.DB
}

// NewMCPServerService creates a new MCP server service
func NewMCPServerService() *MCPServerService {
	return &MCPServerService{db: database.GetDB()}
}

// NewMCPServerServiceWithDB creates a service on an explicit DB (tests).
func NewMCPServerServiceWithDB(db *gorm.DB) *MCPServerService {
	return &MCPServerService{db: db}
}

var nonNamespaceChars = regexp.MustCompile(`[^a-z0-9]+`)

// DefaultMCPNamespace derives a namespace prefix from a display name:
// "GitHub Issues" -> "ext.github_issues".
func DefaultMCPNamespace(name string) string {
	slug := strings.Trim(nonNamespaceChars.ReplaceAllString(strings.ToLower(name), "_"), "_")
	if slug == "" {
		slug = "mcp"
	}
	return "ext." + slug
}

// checkNamespace refuses prefixes that collide with built-in tools, HTTP
// connectors, other MCP servers or any non-MCP tool type.
func (s *MCPServerService) checkNamespace(tx *gorm.DB, ns string, selfID uint) error {
	if isReservedToolNamespace(ns) {
		return fmt.Errorf("namespace_prefix %q conflicts with a built-in tool namespace: %w", ns, ErrMCPServerConflict)
	}
	var n int64
	tx.Model(&database.MCPServerConfig{}).Where("namespace_prefix = ? AND id <> ?", ns, selfID).Count(&n)
	if n > 0 {
		return fmt.Errorf("MCP server with namespace_prefix %q already exists: %w", ns, ErrMCPServerConflict)
	}
	if namespaceConflictsWithHTTPConnector(tx, ns) {
		return fmt.Errorf("namespace_prefix %q conflicts with an existing HTTP connector namespace: %w", ns, ErrMCPServerConflict)
	}
	tx.Model(&database.ToolType{}).Where("name = ? AND kind <> ?", ns, database.ToolTypeKindMCP).Count(&n)
	if n > 0 {
		return fmt.Errorf("namespace_prefix %q conflicts with an existing tool type: %w", ns, ErrMCPServerConflict)
	}
	return nil
}

// uniqueNamespace returns base, or base_2, base_3... when base is taken.
func (s *MCPServerService) uniqueNamespace(tx *gorm.DB, base string) string {
	ns := base
	for i := 2; i < 100; i++ {
		if s.checkNamespace(tx, ns, 0) == nil {
			return ns
		}
		ns = fmt.Sprintf("%s_%d", base, i)
	}
	return ns
}

// CreateMCPServer validates and stores a config, then creates its managed
// tool type and tool instance in the same transaction.
func (s *MCPServerService) CreateMCPServer(config *database.MCPServerConfig) (*database.MCPServerConfig, error) {
	config.Name = strings.TrimSpace(config.Name)
	config.URL = strings.TrimSpace(config.URL)
	if config.Transport == "" {
		config.Transport = database.MCPServerTransportHTTP
	}
	// OAuth tokens and their server binding come only from the sign-in.
	config.AuthConfig = withoutOAuthFlowFields(config.AuthConfig)
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if config.NamespacePrefix == "" {
			config.NamespacePrefix = s.uniqueNamespace(tx, DefaultMCPNamespace(config.Name))
		}
		if err := config.Validate(); err != nil {
			return fmt.Errorf("validation failed: %w", err)
		}
		if err := ValidateMCPAuth(config.AuthConfig); err != nil {
			return fmt.Errorf("validation failed: %w", err)
		}
		var n int64
		tx.Model(&database.MCPServerConfig{}).Where("name = ?", config.Name).Count(&n)
		if n > 0 {
			return fmt.Errorf("MCP server with name %q already exists: %w", config.Name, ErrMCPServerConflict)
		}
		if err := s.checkNamespace(tx, config.NamespacePrefix, 0); err != nil {
			return err
		}
		config.Enabled = true
		if err := tx.Create(config).Error; err != nil {
			return fmt.Errorf("failed to create MCP server config: %w", err)
		}
		return syncManagedTool(tx, config, "")
	})
	if err != nil {
		return nil, err
	}
	return config, nil
}

// GetMCPServer retrieves an MCP server configuration by ID
func (s *MCPServerService) GetMCPServer(id uint) (*database.MCPServerConfig, error) {
	var config database.MCPServerConfig
	if err := s.db.First(&config, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrMCPServerNotFound
		}
		return nil, fmt.Errorf("load MCP server config: %w", err)
	}
	return &config, nil
}

// mergeAuth applies an auth patch to the stored auth_config.
func mergeAuth(stored database.JSONB, patch *MCPAuthPatch) database.JSONB {
	if patch.Clear || len(patch.Value) == 0 {
		return nil
	}
	next := database.JSONB{}
	for k, v := range patch.Value {
		next[k] = v
	}
	// Only the OAuth flow writes these: an edit that set a new token
	// endpoint would send the stored refresh token and client there.
	next = withoutOAuthFlowFields(next)
	if next["type"] == "oauth" && stored != nil && stored["type"] == "oauth" {
		if oauthClientChanged(stored, next) {
			// A new client: the stored grant and its server binding belong
			// to the old one, and the old secret is not for a new ID.
			for k, v := range stored {
				if _, ok := next[k]; !ok && !IsMCPSecretField(k) && !isOAuthFlowField(k) {
					next[k] = v
				}
			}
			if v, _ := next["client_secret"].(string); v == "" || v == MCPMaskedSecret {
				delete(next, "client_secret")
				if next["client_id"] == stored["client_id"] {
					if old, ok := stored["client_secret"]; ok {
						next["client_secret"] = old
					}
				}
			}
			next["client_registered"] = false
			return next
		}
		for _, k := range oauthFlowFields {
			if v, ok := stored[k]; ok {
				next[k] = v
			}
		}
	}
	if stored != nil && stored["type"] == next["type"] {
		for _, f := range mcpSecretFields {
			if v, ok := next[f]; !ok || v == "" || v == nil || v == MCPMaskedSecret {
				if old, ok := stored[f]; ok {
					next[f] = old
				} else {
					delete(next, f)
				}
			}
		}
		// OAuth: keep token metadata the UI never sends.
		if next["type"] == "oauth" {
			for k, v := range stored {
				if _, ok := next[k]; !ok {
					next[k] = v
				}
			}
		}
	}
	return next
}

// MergeMCPAuthForTest fills masked or omitted secrets of a test auth config
// from the stored one (same rules as an update). When the test URL is on
// another origin than the stored URL, stored secrets are never used: they
// would go to a host they were not given for.
func MergeMCPAuthForTest(stored, sent database.JSONB, storedURL, testURL string) database.JSONB {
	// An OAuth token is for its MCP resource (URL): a test of another URL,
	// even on the same host, runs without it.
	if t, _ := sent["type"].(string); t == "oauth" && testURL != "" && !sameMCPResource(storedURL, testURL) {
		return nil
	}
	if testURL != "" && !SameMCPOrigin(storedURL, testURL) {
		next := withoutUnsentSecrets(sent)
		// OAuth with no new access token: test without auth, so the
		// server can answer with its sign-in challenge.
		if t, _ := next["type"].(string); t == "oauth" {
			if tok, _ := next["access_token"].(string); tok == "" {
				return nil
			}
		}
		return next
	}
	return mergeAuth(stored, &MCPAuthPatch{Value: sent})
}

// sameMCPResource reports whether two MCP URLs name the same resource:
// same origin, the same escaped path and the same query (a trailing slash
// counts: /mcp and /mcp/ can be different handlers).
func sameMCPResource(a, b string) bool {
	if !SameMCPOrigin(a, b) {
		return false
	}
	ua, errA := url.Parse(strings.TrimSpace(a))
	ub, errB := url.Parse(strings.TrimSpace(b))
	return errA == nil && errB == nil && ua.EscapedPath() == ub.EscapedPath() && ua.RawQuery == ub.RawQuery
}

// SameMCPOrigin reports whether two MCP server URLs have the same scheme,
// host and port (default ports filled in). Unparsable URLs never match.
// The same rule is in the gateway (mcpproxy sameOrigin): keep them equal.
func SameMCPOrigin(a, b string) bool {
	if strings.TrimSpace(a) == strings.TrimSpace(b) && strings.TrimSpace(a) != "" {
		return true
	}
	oa, okA := mcpOrigin(a)
	ob, okB := mcpOrigin(b)
	return okA && okB && oa == ob
}

// mcpOrigin gives scheme://host:port in one spelling. ASCII letters are
// folded and IP addresses and ports are written in their canonical form. A
// host with non-ASCII characters is not folded: Unicode case rules and the
// IDNA lookup the HTTP client uses do not agree, so such hosts match only
// when they are written the same way.
func mcpOrigin(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	port := u.Port()
	if port == "" {
		switch scheme {
		case "https":
			port = "443"
		case "http":
			port = "80"
		}
	} else {
		n, err := strconv.Atoi(port)
		if err != nil || n < 0 || n > 65535 {
			return "", false
		}
		port = strconv.Itoa(n)
	}
	host := u.Hostname()
	if addr, err := netip.ParseAddr(host); err == nil {
		host = addr.String()
	} else {
		ascii := true
		for i := 0; i < len(host); i++ {
			if host[i] >= utf8.RuneSelf {
				ascii = false
				break
			}
		}
		if ascii {
			host = strings.ToLower(host)
		}
	}
	return scheme + "://" + host + ":" + port, true
}

// withoutUnsentSecrets drops secret fields that are empty or masked: there
// is no stored value to fill them from.
func withoutUnsentSecrets(cfg database.JSONB) database.JSONB {
	if len(cfg) == 0 {
		return nil
	}
	next := database.JSONB{}
	for k, v := range cfg {
		if IsMCPSecretField(k) && (v == nil || v == "" || v == MCPMaskedSecret) {
			continue
		}
		next[k] = v
	}
	return next
}

// withoutSecrets drops every secret field (tokens, keys) and keeps the rest.
func withoutSecrets(cfg database.JSONB) database.JSONB {
	if len(cfg) == 0 {
		return cfg
	}
	next := database.JSONB{}
	for k, v := range cfg {
		if !IsMCPSecretField(k) {
			next[k] = v
		}
	}
	return next
}

// errMCPSecretNotMoved explains a validation failure after a host change.
const errMCPSecretNotMoved = "the URL moved to another host, so the stored secret was not kept: enter it again"

// ValidateMCPAuth checks the shape of an auth_config.
func ValidateMCPAuth(cfg database.JSONB) error {
	if len(cfg) == 0 {
		return nil
	}
	t, _ := cfg["type"].(string)
	switch t {
	case "bearer":
		if tok, _ := cfg["token"].(string); strings.TrimSpace(tok) == "" {
			return fmt.Errorf("auth_config.token is required for bearer auth")
		}
	case "header":
		name, _ := cfg["header_name"].(string)
		if !httpHeaderName.MatchString(name) {
			return fmt.Errorf("auth_config.header_name must be a valid HTTP header name")
		}
		switch strings.ToLower(name) {
		case "host", "content-length", "content-type", "accept", "mcp-session-id", "transfer-encoding", "connection":
			return fmt.Errorf("auth_config.header_name %q is reserved", name)
		}
		if v, _ := cfg["value"].(string); strings.TrimSpace(v) == "" {
			return fmt.Errorf("auth_config.value is required for header auth")
		}
	case "oauth":
		// Tokens arrive through the OAuth flow; nothing is required up front.
	default:
		return fmt.Errorf("auth_config.type must be bearer, header or oauth")
	}
	return nil
}

var httpHeaderName = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]+$")

// UpdateMCPServer applies a partial update and re-syncs the managed tool.
func (s *MCPServerService) UpdateMCPServer(id uint, patch MCPServerPatch) (*database.MCPServerConfig, error) {
	// An OAuth sign-in, refresh or sign-out can write the row between the
	// read and the save: then read again and apply the patch to that.
	for attempt := 0; ; attempt++ {
		config, err := s.updateMCPServerOnce(id, patch)
		if errors.Is(err, errMCPRowMoved) {
			if attempt < 4 {
				continue
			}
			return nil, ErrMCPAuthStale
		}
		return config, err
	}
}

// errMCPRowMoved: the row's AuthVersion changed after it was read.
var errMCPRowMoved = errors.New("MCP server row changed during update")

func (s *MCPServerService) updateMCPServerOnce(id uint, patch MCPServerPatch) (*database.MCPServerConfig, error) {
	var config database.MCPServerConfig
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.First(&config, id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrMCPServerNotFound
			}
			return err
		}
		readVersion := config.AuthVersion
		// The save writes the whole row: only if no other write moved
		// AuthVersion since the read (a stale save would undo new tokens,
		// or let an old sign-in match the moved server's version).
		save := func() error {
			res := tx.Model(&config).Where("auth_version = ?", readVersion).Select("*").Updates(&config)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				return errMCPRowMoved
			}
			return nil
		}
		oldPrefix := config.NamespacePrefix
		if patch.Name != nil {
			name := strings.TrimSpace(*patch.Name)
			if name != config.Name {
				var n int64
				tx.Model(&database.MCPServerConfig{}).Where("name = ? AND id <> ?", name, id).Count(&n)
				if n > 0 {
					return fmt.Errorf("MCP server with name %q already exists: %w", name, ErrMCPServerConflict)
				}
			}
			config.Name = name
		}
		if patch.Transport != nil {
			config.Transport = database.MCPServerTransport(*patch.Transport)
		}
		// A URL on another origin must not inherit the stored secrets: the
		// next connect would send them to that host.
		originChanged, urlChanged := false, false
		if patch.URL != nil {
			if u := strings.TrimSpace(*patch.URL); u != config.URL {
				urlChanged = true
				originChanged = !SameMCPOrigin(config.URL, u)
				config.URL = u
				config.AuthVersion++
			}
		}
		if patch.NamespacePrefix != nil && *patch.NamespacePrefix != config.NamespacePrefix {
			if err := s.checkNamespace(tx, *patch.NamespacePrefix, id); err != nil {
				return err
			}
			config.NamespacePrefix = *patch.NamespacePrefix
		}
		prevAuth := config.AuthConfig
		switch {
		case patch.Auth != nil && originChanged:
			if patch.Auth.Clear {
				config.AuthConfig = nil
			} else {
				config.AuthConfig = withoutOAuthFlowFields(withoutUnsentSecrets(patch.Auth.Value))
			}
			config.AuthVersion++
		case patch.Auth != nil:
			config.AuthConfig = mergeAuth(config.AuthConfig, patch.Auth)
			config.AuthVersion++
		case originChanged:
			config.AuthConfig = withoutSecrets(config.AuthConfig)
		}
		// An OAuth grant is for one MCP resource (its URL): another path on
		// the same host may be another server. Its client goes too, unless
		// this edit gives one for the new URL.
		if urlChanged {
			config.AuthConfig = withoutOAuthForMove(config.AuthConfig, prevAuth, patch.Auth)
		}
		if patch.DisabledTools != nil {
			config.DisabledTools = database.StringList(dedupe(*patch.DisabledTools))
		}
		if patch.Enabled != nil {
			config.Enabled = *patch.Enabled
		}
		// A legacy stdio row can still be disabled or deleted, but not
		// re-enabled or edited into anything but a remote server.
		if config.Transport == database.MCPServerTransportStdio && !config.Enabled && patch.URL == nil && patch.Transport == nil {
			return save()
		}
		// Moving off stdio: the old command fields must go.
		if config.Transport != database.MCPServerTransportStdio {
			config.Command, config.Args, config.EnvVars = "", nil, nil
		}
		if err := config.Validate(); err != nil {
			return fmt.Errorf("validation failed: %w", err)
		}
		if err := ValidateMCPAuth(config.AuthConfig); err != nil {
			if originChanged {
				return fmt.Errorf("validation failed: %s (%w)", errMCPSecretNotMoved, err)
			}
			return fmt.Errorf("validation failed: %w", err)
		}
		if err := save(); err != nil {
			if errors.Is(err, errMCPRowMoved) {
				return err
			}
			return fmt.Errorf("failed to update MCP server config: %w", err)
		}
		return syncManagedTool(tx, &config, oldPrefix)
	})
	if err != nil {
		return nil, err
	}
	return &config, nil
}

// ErrMCPAuthStale is returned when an OAuth write lost the race with a
// change of the server's URL or auth (its AuthVersion moved on).
var ErrMCPAuthStale = errors.New("the server's sign-in settings changed meanwhile; start the sign-in again")

// StoreOAuthTokens replaces the auth_config of a server with the given
// OAuth state (no merge: the OAuth flow owns the whole object), without a
// version check. It still bumps AuthVersion. Prefer StoreAuthIfVersion.
func (s *MCPServerService) StoreOAuthTokens(id uint, cfg database.JSONB) error {
	res := s.db.Model(&database.MCPServerConfig{}).Where("id = ?", id).
		Updates(map[string]interface{}{"auth_config": cfg, "auth_version": gorm.Expr("auth_version + 1")})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrMCPServerNotFound
	}
	return nil
}

// StoreAuthIfVersion replaces auth_config only when AuthVersion still equals
// expected, and returns the new version. ErrMCPAuthStale when it moved on.
func (s *MCPServerService) StoreAuthIfVersion(id uint, expected int, cfg database.JSONB) (int, error) {
	res := s.db.Model(&database.MCPServerConfig{}).Where("id = ? AND auth_version = ?", id, expected).
		Updates(map[string]interface{}{"auth_config": cfg, "auth_version": gorm.Expr("auth_version + 1")})
	if res.Error != nil {
		return 0, res.Error
	}
	if res.RowsAffected == 0 {
		if _, err := s.GetMCPServer(id); err != nil {
			return 0, err
		}
		return 0, ErrMCPAuthStale
	}
	return expected + 1, nil
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, v := range in {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

// DeleteMCPServer deletes the config, its managed tool instance (with its
// skill and cron bindings) and its managed tool type.
func (s *MCPServerService) DeleteMCPServer(id uint) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		var config database.MCPServerConfig
		if err := tx.First(&config, id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrMCPServerNotFound
			}
			return err
		}
		if err := deleteManagedTool(tx, config.NamespacePrefix); err != nil {
			return err
		}
		if err := tx.Delete(&database.MCPServerConfig{}, id).Error; err != nil {
			return fmt.Errorf("failed to delete MCP server config: %w", err)
		}
		return nil
	})
}

// ListMCPServers lists all MCP server configurations
func (s *MCPServerService) ListMCPServers() ([]database.MCPServerConfig, error) {
	var configs []database.MCPServerConfig
	if err := s.db.Order("name ASC").Find(&configs).Error; err != nil {
		return nil, fmt.Errorf("failed to list MCP server configs: %w", err)
	}
	return configs, nil
}

// SyncAllManagedTools creates or fixes the managed tool type and instance of
// every MCP server (upgrade path for servers created before they existed).
func (s *MCPServerService) SyncAllManagedTools() error {
	configs, err := s.ListMCPServers()
	if err != nil {
		return err
	}
	for i := range configs {
		cfg := configs[i]
		if err := s.db.Transaction(func(tx *gorm.DB) error { return syncManagedTool(tx, &cfg, cfg.NamespacePrefix) }); err != nil {
			return fmt.Errorf("sync managed tool for MCP server %q: %w", cfg.Name, err)
		}
	}
	return nil
}

// ManagedToolInstanceID returns the managed tool instance of an MCP server.
func (s *MCPServerService) ManagedToolInstanceID(id uint) (uint, error) {
	config, err := s.GetMCPServer(id)
	if err != nil {
		return 0, err
	}
	var inst database.ToolInstance
	err = s.db.Joins("JOIN tool_types ON tool_types.id = tool_instances.tool_type_id").
		Where("tool_types.kind = ? AND tool_types.name = ?", database.ToolTypeKindMCP, config.NamespacePrefix).
		First(&inst).Error
	if err != nil {
		return 0, err
	}
	return inst.ID, nil
}

// syncManagedTool makes the managed tool type/instance match the config.
// oldPrefix is the namespace before this change ("" on create).
func syncManagedTool(tx *gorm.DB, config *database.MCPServerConfig, oldPrefix string) error {
	lookup := config.NamespacePrefix
	if oldPrefix != "" {
		lookup = oldPrefix
	}
	var tt database.ToolType
	err := tx.Where("name = ? AND kind = ?", lookup, database.ToolTypeKindMCP).First(&tt).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	desc := fmt.Sprintf("Custom MCP server %q (%s)", config.Name, config.URL)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		tt = database.ToolType{Name: config.NamespacePrefix, Kind: database.ToolTypeKindMCP, Description: desc}
		if err := tx.Create(&tt).Error; err != nil {
			return fmt.Errorf("create managed tool type: %w", err)
		}
	} else if tt.Name != config.NamespacePrefix || tt.Description != desc {
		if err := tx.Model(&tt).Updates(map[string]interface{}{"name": config.NamespacePrefix, "description": desc}).Error; err != nil {
			return fmt.Errorf("update managed tool type: %w", err)
		}
	}

	var inst database.ToolInstance
	err = tx.Where("tool_type_id = ?", tt.ID).First(&inst).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	// Name and logical name are unique across all tool instances.
	var clash int64
	tx.Model(&database.ToolInstance{}).Where("name = ? AND tool_type_id <> ?", config.Name, tt.ID).Count(&clash)
	if clash > 0 {
		return fmt.Errorf("a tool named %q already exists; choose another name: %w", config.Name, ErrMCPServerConflict)
	}
	logical := uniqueLogicalName(tx, database.SlugifyLogicalName(config.Name), tt.ID)
	settings := database.JSONB{"mcp_server_config_id": config.ID}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		inst = database.ToolInstance{
			ToolTypeID: tt.ID, Name: config.Name, LogicalName: logical,
			Settings: settings, Enabled: config.Enabled, ConnectorID: config.ConnectorID,
		}
		if err := tx.Create(&inst).Error; err != nil {
			return fmt.Errorf("create managed tool instance: %w", err)
		}
		return nil
	}
	updates := map[string]interface{}{"name": config.Name, "settings": settings, "enabled": config.Enabled}
	if inst.Name != config.Name {
		updates["logical_name"] = logical
	}
	if config.ConnectorID != nil {
		updates["connector_id"] = *config.ConnectorID
	}
	return tx.Model(&inst).Updates(updates).Error
}

// uniqueLogicalName returns base, or base-mcp, base-mcp-2... when another
// tool instance (not of tool type selfTypeID) already uses it.
func uniqueLogicalName(tx *gorm.DB, base string, selfTypeID uint) string {
	if base == "" {
		base = "mcp"
	}
	candidates := []string{base, base + "-mcp"}
	for i := 2; i < 100; i++ {
		candidates = append(candidates, fmt.Sprintf("%s-mcp-%d", base, i))
	}
	for _, c := range candidates {
		var n int64
		tx.Model(&database.ToolInstance{}).Where("logical_name = ? AND tool_type_id <> ?", c, selfTypeID).Count(&n)
		if n == 0 {
			return c
		}
	}
	return base
}

func deleteManagedTool(tx *gorm.DB, prefix string) error {
	var tt database.ToolType
	if err := tx.Where("name = ? AND kind = ?", prefix, database.ToolTypeKindMCP).First(&tt).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}
	var ids []uint
	if err := tx.Model(&database.ToolInstance{}).Where("tool_type_id = ?", tt.ID).Pluck("id", &ids).Error; err != nil {
		return err
	}
	if len(ids) > 0 {
		if err := tx.Where("id IN ?", ids).Delete(&database.ToolInstance{}).Error; err != nil {
			return fmt.Errorf("delete managed tool instance: %w", err)
		}
	}
	return tx.Delete(&tt).Error
}
