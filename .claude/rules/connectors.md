---
paths:
  - "**/internal/services/connector_*.go"
  - "**/internal/services/mcp_*.go"
  - "**/internal/handlers/api_connectors*.go"
  - "**/internal/handlers/api_mcp_servers*.go"
  - "**/internal/database/models_connectors.go"
  - "**/web/src/pages/Connector*.tsx"
  - "**/web/src/components/connectors/**"
---

# Connectors

The Connectors page (`/connectors`) replaces Tools, Settings → Integrations / Channels / Alert
sources. A `connectors` row groups the parts of one system; the parts keep their own tables and
point at it through a nullable `connector_id`: `tool_instances`, `alert_source_instances`,
`integrations`, `mcp_server_configs`.

- ownership is explicit, never inferred from a type or name. `ConnectorService.Reconcile()` (every
  start) gives each unlinked part its own connector (1:1 upgrade backfill), links each MCP server's
  managed tool instance to the MCP connector, and prunes empty connectors. Parts move with
  `Attach` / `Detach`; the UI "Merge" moves the parts of a same-catalog connector (see the tool
  limit below)
- the Go catalog (`connector_catalog.go`) maps a catalog id to accepted tool types, alert source
  types and messaging provider; `accepts()` is the only compatibility check. HTTP connector
  definitions are `http:<tool_type_name>` entries; unknown tool/alert types get a generic entry;
  `incidents`/`proposals`/`events` are never connectors
- create endpoints (`/api/tools`, `/api/alert-sources`, `/api/integrations`, `/api/mcp-servers`)
  accept an optional `connector_uuid`; without it the handler creates a connector for the new part
  (`linkNewPart`). Part deletes call `PruneEmpty`. Old `/api/*` paths are unchanged (akm does not
  follow redirects); the exceptions are `/api/mcp-servers`: secrets are masked in responses,
  command/args/env_vars and stdio are refused
- every ownership change (`LinkNew`, `Attach`, `Detach`, `Delete`, `PruneEmpty`, `Reconcile`) runs
  under `ConnectorService.mu`; `Delete` re-checks that each part still belongs to the connector
  before deleting it; `Reconcile` first clears `connector_id` values that point at a missing row.
  A connector holds at most one MCP server (`oneMCPServerPerConnector` + the partial unique index
  `uniq_mcp_server_connector`) and at most one tool instance (`oneToolPerConnector`, checked in
  `LinkNew`/`Attach` → `ErrConnectorHasTool`, 409; `POST /api/tools` checks before the create).
  One connector = one endpoint with one set of credentials; a second environment is a second
  connector. Alert sources and integrations have no limit. `Reconcile` runs `splitExtraTools`:
  each tool after the first (lowest id) of a connector moves to a connector of its own (upgrade
  of pre-limit installs; nothing is deleted). UI Merge uses `mergePlan` and leaves extra tools in
  place; the UI shows every integration of a merged messaging connector. The detail page's
  "Configuration" tab (`ToolsSection`) is the one tool's settings form, open all the time (Save
  keeps it open, Reset reloads the stored values); no list and no per-tool delete (delete or
  "Move out" in Settings). A connector without a tool shows "Add tool"
- list/detail DTOs carry no credentials. Status: `ok`, `connected`/`error` (MCP, from the gateway's
  `/mcp-servers/status`), `disabled`, `needs_setup` (no parts, or a messaging integration without
  channels), `unknown`. Webhook silence is not an error; `last_alert_at` is shown instead
- SQLite returns `MAX(datetime)` as text: scan such aggregates into `database.FlexTime`
- every HTTP connector owns a plain `tool_types` row (`kind = ""`, name = `tool_type_name`, schema =
  `base_url_field` + the auth fields) kept in step by `ensureConnectorToolType` on create/update
  (a rename moves the row and its instances), `deleteToolTypeIfUnused` on delete, and
  `EnsureConnectorToolTypes` at start (upgrade backfill). The gateway resolves the base URL and
  credentials from a tool instance of that type, so without the row the connector's tools cannot
  run. The worked example is `docs/examples/cve-watch/`
- tool settings in API responses are masked by the tool type (`toolSecretPolicy` in
  `tool_secrets.go`): built-in types store no schema and use the fixed key lists (+ legacy
  `ssh_private_key`); a type with a stored schema (HTTP connectors) shows only the fields its
  schema declares public, so a field left behind by an auth change stays masked. Secret fields are
  sticky: `keepSecretFields` (called by `ensureConnectorToolType` on create, update, rename and the
  startup backfill) records in the schema's top-level `secret_fields` list every field that is
  secret under the old schema or declared secret there; names are never removed, and a listed name
  stays secret whatever `properties` says. Schema edits are accepted, never refused. The row is
  written only if its `updated_at` is still the one read (else read again and merged, at most 5
  tries), so an older schema never replaces a newer one. The connector row is saved the same way
  (`UpdateHTTPConnector`: else read again and the edit reapplied, so a concurrent rename moves the
  tool type from the connector's current name); the backfill checks after reading the tool type
  that the connector is unchanged, else reads both again. In a type with
  a stored schema a non-secret field shows only scalars: a list or object (e.g. an old SSH key list)
  is masked as a whole and kept on masked or omitted updates, and a mask in any field restores the
  stored value (dropped if none). `ssh_keys` is the managed key list only for types without a
  schema (`ManagesSSHKeys`); for a connector it is an ordinary field and all SSH key endpoints are
  refused (400). Callers preload `ToolType`; without it `redactToolInstance` drops the settings.
  Create and update restore or drop masked values with the same policy

# Remote MCP servers (custom connectors)

- only remote MCP servers: `transport` `http` (legacy stored value `sse` means the same). stdio is
  gone: the API rejects command/args/env_vars, the migration disables stored stdio rows, the
  gateway skips them
- every MCP server owns a managed `tool_types` row (`kind = "mcp"`, name = namespace prefix) and
  one tool instance (`settings.mcp_server_config_id`). The per-run allowlist carries that
  instance like any connector tool (see the `tool-authorization` rule), so the gateway authorizes MCP
  tools like any tool. `MCPServerService` keeps them in sync on create/update/delete (+
  `SyncAllManagedTools` at start); `/api/tools` PUT/DELETE on a managed instance → 409
- `auth_config` types: `bearer` (token), `header` (header_name + value), `oauth` (tokens from the
  OAuth flow). GET masks secrets as `********`; PUT: absent = keep, null = clear, object = replace,
  and a missing/empty/masked secret keeps the stored one when the type does not change. Stored
  secrets never follow a URL to another origin (scheme, host, port; `SameMCPOrigin`): such a save
  drops them (bearer/header then need the secret again, OAuth needs a new sign-in), and a
  connection test with an overridden URL on another origin runs without them (API merge and
  gateway `TestServer` both check; OAuth with no new token is then tested with no auth). The
  origin rule is in both modules (`SameMCPOrigin`, gateway `sameOrigin`): keep them equal. ASCII
  case, IP spelling and port spelling are folded; non-ASCII hosts match only byte for byte. A test
  that fills a stored secret also sends that read's URL. Secret keys match in any case for masking
  and stripping; the gateway reads auth keys exactly. The API→gateway client follows no redirects
- OAuth (`mcp_oauth_service.go`): RFC 9728 resource metadata (WWW-Authenticate hint first) → RFC
  8414 / OIDC discovery → stored client or RFC 7591 registration → PKCE S256 + `resource` →
  public callback `/api/mcp-servers/oauth/callback` (in the JWT skip list; one-time state, 15 min,
  in memory) → tokens in auth_config, gateway reload. `RefreshDue` runs every minute (5 min lead);
  `invalid_grant` clears tokens and sets `oauth_error`. The redirect URL needs
  `GeneralSettings.BaseURL`. Only the OAuth flow writes `oauthFlowFields` (issuer, token_endpoint,
  redirect_uri, resource, client_registered, tokens, expiry, oauth_error): create and auth PUT drop
  them from the input, and a PUT keeps the stored ones. A PUT with a new client ID or secret drops
  the grant and the server binding. `Start` writes nothing (the client of a sign-in lives in the
  pending flow; a retry registers again); `Callback` writes the whole client tuple with the new
  tokens and drops all old tokens. Stored issuer and token endpoint are each compared with the
  discovered ones: a hand-entered client secret is never used with another server (Start refuses).
  The WWW-Authenticate metadata hint is used only on the server's origin; resource metadata whose
  `resource` is not the server URL or a parent path stops the sign-in (metadata with no `resource`
  is skipped). An OAuth grant is for its exact MCP URL (escaped path and query; `/mcp` ≠ `/mcp/`):
  any URL change drops the grant, the server binding, a registered client and a client secret not
  given in the same edit; a test of another URL (API and gateway) runs without the token. Sent
  auth that may not be used reaches the gateway as `{"type":"none"}`, never as "use stored". The
  gateway probes an OAuth config with no access token without auth. Flow fields are dropped from
  operator input of every auth type; a client ID change (also to empty) drops the grant.
  Outbound OAuth HTTP refuses loopback/link-local/metadata and redirects, and ignores `HTTP_PROXY` (through a proxy the dial check would see the proxy)
- `mcp_server_configs.auth_version` increases on every URL or auth change. OAuth writes go through
  `StoreAuthIfVersion`: a callback only stores tokens if the version is still the one `Start`
  read, and refresh and sign-out only write if it did not move, so a slow refresh cannot undo a
  sign-out and an old sign-in cannot put tokens on a changed server. `UpdateMCPServer` saves the
  row only if `auth_version` is still the one it read (else it reads again, at most 5 tries, then
  `ErrMCPAuthStale` → 409), so a settings save never writes over a newer OAuth write
- connection tests and status go through the gateway (`MCPGatewayClient`), never from the API, so
  the same network policy applies
