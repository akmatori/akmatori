---
paths:
  - "**/mcp-gateway/**"
  - "**/agent-worker/src/gateway-tools.ts"
  - "**/internal/services/git_repo_sync*.go"
---

# MCP Gateway and tool routing

Flow: agent reads its skill's `SKILL.md` and the generated `connected-tools/SKILL.md` (every
connected tool; see the `tool-authorization` rule) → agent calls
`gateway_call(toolName, args, instanceHint?)` → worker sends JSON-RPC to MCP Gateway with
`X-Incident-ID` (the run's scope: incident UUID or request scope, see the `agent-runs` rule) and
`X-Run-ID` (the run; `mcp.RunIDFromContext` in handlers) →
gateway resolves routing, enforces allowlists, executes, returns output.

- do not teach agents to call tool implementations directly; routing is handled by logical instance
  names or instance hints
- `ToolAllowlist` on `WebSocketMessage` is intentionally NOT `omitempty` — `[]` means reject-all,
  `null` means allow-all
- MCP proxy tools (`<namespace_prefix>.<tool>`) go through the allowlist like every tool: the
  tool type is the namespace prefix, and the entry comes from the MCP server's managed tool
  instance (see the `connectors` rule). There is no proxy-namespace bypass any more; `tools/list`
  is filtered by the allowlist too. `logical_name` / `tool_instance_id` are stripped before a call
  goes upstream. Upstream names with `.` or other characters are sanitized to `_` in the
  namespaced name (`disabled_tools` and status use the original names)
- remote MCP only (no stdio). Outbound MCP HTTP uses `NetPolicy` (`netpolicy.go`): the resolved IP
  is checked at dial time; loopback, link-local (incl. 169.254.169.254), unspecified and multicast
  are refused; private ranges are allowed unless `MCP_BLOCK_PRIVATE_NETWORKS=true`;
  `MCP_ALLOW_LOOPBACK=true` for dev/tests; no redirects; no env proxy (it would hide the
  destination); 10 MiB response cap. Streamable HTTP responses may be JSON or `text/event-stream`
- protocol (`mcpproxy/stateless.go`, #153): `initialize` with `2025-06-18` first, so older servers
  see no change. Only an answered rejection (JSON-RPC error, or HTTP 400) or an `initialize` answered
  with `2026-07-28` switches the connection to the stateless revision: `server/discover` (also used
  as ping), no session id, `_meta` with version/clientInfo/capabilities on every request,
  `Mcp-Method`/`Mcp-Name` headers, `Mcp-Param-*` for `x-mcp-header` arguments (tools with an invalid
  annotation are left out; a `-32020` mismatch re-lists and sends once more), 4xx + JSON-RPC body is
  an answer, `input_required` results are refused. With `tools.listChanged` a `subscriptions/listen`
  SSE stream (no client timeout, 1 MiB per event) refreshes the tool list; only the pool's current
  connection publishes tools (`refreshConn`); the 5-min refresh still runs. `tools/list` follows
  `nextCursor` (100 pages, 20 MiB, 10000 tools). Network errors, timeouts, 401 and 5xx never trigger
  discover; a 401 from discover is reported as such (sign-in). A JSON-RPC error answer is `*RPCError`
  and never transient (no resend of a tool call). Tool-list changes compare names, descriptions and
  input schemas. Auth headers may not use `Mcp-Method`, `Mcp-Name`, `Mcp-Param-*`
- reload closes and re-initializes only servers whose url/transport/auth/namespace/disabled_tools
  changed, and closes removed ones. Reload records the wanted config per server (`pool.Expect`);
  a connect that finishes with another config, or for a removed server, is dropped with
  `ErrStaleConfig` instead of replacing the current connection
- a stored-server test (`/mcp-servers/test` with `id`) starts from the stored config and applies
  each given field (url, auth_config, transport) on its own
- an external server's input schema is kept as its original JSON (`mcp.InputSchema` raw bytes) and
  served unchanged by `tools/list`, `tools/detail` and `/registry/tools`; the typed fields are
  best-effort and a value they cannot hold (type array, anyOf, numeric enum, ...) is never a decode
  error (#116). Do not add logic that reads the typed fields of a proxied schema
- `/registry/tools?namespace=<ns>` (internal) lists a namespace's registered tools with input
  schemas; the API renders them into `connected-tools/SKILL.md` (`GatewayToolParam` accepts any
  JSON Schema: type arrays and anyOf/oneOf of simple types render as `a|b`)
- admin endpoints (`/reload/*`, `/mcp-servers/test`, `/mcp-servers/status`, `/registry/tools`) are `internalOnly`:
  requests with forwarding headers are refused. The edge proxy (`proxy/nginx.conf`) exposes only
  `/mcp/tools*` (schemas for the UI); `/mcp/mcp` and the admin paths are internal

## Incidents tool (built-in, credential-less)

The `incidents` tool exposes `incidents.list` and `incidents.get` for read-only access to Akmatori's
own incident records. It is the only built-in tool that queries the gateway's own DB connection
(`database.DB`) directly rather than proxying to an external service.

- `EnsureToolTypes()` seeds both the `ToolType` and a single `ToolInstance` (logical name
  `"incidents"`, Name `"Incidents"`, empty Settings) so the tool appears in all pickers with zero
  operator configuration
- the seeded instance never requires credentials — do not add auth fields to it
- registered in `registry.go` via `registerIncidentsTools()` with no rate limiter
- `incidents` is in `builtInToolNamespaces`; the auth allowlist entry shape is
  `{ToolType: "incidents"}` (no InstanceID/LogicalName)
- `List` returns summary fields only (tokens summed over the runs); `Get` folds the incident's
  `agent_runs` (mirror model `AgentRun`, `database.LoadRunsWork`): newest `response`, every run's log
  keeping the newest 50,000 bytes
- when adding another credential-less built-in tool, follow the same seed pattern in
  `EnsureToolTypes()` and the same `registerXxxTools()` pattern in `registry.go`

`docs/TOOL_ARCHITECTURE.md` still describes the retired Python tool path; live routing is
gateway-first via `gateway_call`.

## Events tool (built-in, credential-less)

`events.search` / `events.get` read the `events` table; `events.report_alert` lets a CRON run
report a problem. Same seed and registration pattern as `incidents`; `events` is in
`builtInToolNamespaces` and `credentiallessNamespaces`.

- incident runs always get it; cron runs get it through `builtin_tools` (default on): a type-only
  `{ToolType: "events"}` entry (`IncidentRunAllowlist`, `CronAllowlist`)
- `get` on a request event adds `run` (the scope's answer and log)
- `report_alert` refuses non-cron runs (it looks up the newest run of the `X-Incident-ID` scope and
  takes the job name from `cron_jobs`), caps reports
  at 20 per run, and only INSERTS an event with `pending_dispatch=true`: the gateway cannot reach the
  API, so the API's `ReportedEventDispatcher` (5 s poll, conditional-update claim) runs it through
  `ProcessReportedAlert`
- `get` cuts the raw payload to 20,000 bytes of JSON (returned as a string with
  `raw_payload_truncated: true`)

## Knowledge tools (built-in, credential-less): runbooks.*, memory.*

`runbooks.search` / `runbooks.get` and `memory.search` / `memory.list` / `memory.get` /
`memory.write` / `memory.delete` (`tools/knowledge`, `registerKnowledgeTools`). They replaced the
pi-subagents; behaviour and memory rules are in the `memory-and-runbooks` rule.

- `runbooks` and `memory` are in `builtInToolNamespaces`, `credentiallessNamespaces` and the API's
  `reservedToolNamespaces`; incident runs and proposal chat get both, crons via `builtin_tools`
- reads need no run id; writes need `X-Run-ID` of a running run of the `X-Incident-ID` scope that
  is not proposal chat (`requireRun`), caps are per run id (in memory, a restart resets them)
- writes go through the gateway's own `database.DB`; the API sees them at once and refreshes
  SKILL.md manifests in `FinishRun`

## Telegram tool (connector-backed, no tool instance): telegram.*

`telegram.list_chats` / `telegram.send_message` (`tools/telegram`, `registerTelegramTools`). The
gateway reads the bot token and chats from the Telegram connector's `integrations` / `channels`
rows (mirror models in `database/models_messaging.go`); nothing is configured twice.

- only enabled, `can_post` chats of an enabled Telegram integration with a `bot_token` are
  accepted, by chat id or name; without `chat` the default chat (or the only chat) is used
- plain text (no `parse_mode`), split at 4096 runes, at most 4 parts; `chat:topic` external ids
  post to the forum topic; one retry on 429; errors never carry the request URL (it holds the token)
- sends need `X-Run-ID` of a running, non-proposal run of the scope; at most 10 sends per run
  (in memory); a failed send is free. The HTTP proxy follows the Slack proxy toggle, like the API
- `telegram` is in `builtInToolNamespaces`, `credentiallessNamespaces` and the API's
  `reservedToolNamespaces`; the allowlist entry comes from `messagingToolEntries` (see the
  `tool-authorization` rule). `connected-tools/SKILL.md` gets a `## telegram` section while the
  tool is available; integration and channel CRUD re-render it

## Write switches (Grafana, PagerDuty, Catchpoint)

`grafana_allow_writes`, `pagerduty_allow_writes` and `catchpoint_allow_writes` turn on the tools that
change something outside Akmatori. Operator docs: `docs/connector-writes.md`.

| Setting | Tools |
|---|---|
| `grafana_allow_writes` | `silence_alert`, `create_annotation` |
| `pagerduty_allow_writes` | `acknowledge_incident`, `resolve_incident`, `reassign_incident`, `add_incident_note`, `send_event` |
| `catchpoint_allow_writes` | `acknowledge_alerts`, `run_instant_test` |

- a missing setting means off; no migration turns it on. Only the JSON boolean `true` is on
- every write goes through `verifyWriteGate`: it reads the connector from the database on each call
  (never from the 5-minute config cache), refuses when it can't, and returns the config of the same
  row. Use that config for the request, not `getConfig`, or a write can go to another connector
  than the one that was checked. Unlike Jira there is no fallback to the cached config when
  `database.DB` is nil; tests use `internal/database/dbtest`
- `send_event` is gated like the others, although it uses the routing key of the call and not the
  connector's token
- a new tool of these connectors goes into one of the two lists in `tools/connector_writes_test.go`
  (`TestConnectorWrites_EveryToolIsListed` fails otherwise)
- the API side is `internal/services/connector_writes.go`: the rule in `connected-tools/SKILL.md`
  (write examples only while the switch is on) and the warning at start that names the enabled
  connectors with the switch off
- not covered: an external MCP server can do whatever it offers, and `query_data_source` passes SQL
  on, which can write if the database user may. Both need read-only credentials

## SSH host document (/etc/agents)

`tools/ssh/host_document.go`. On the first command of a scope (`X-Incident-ID`) on a host,
`executeOnServer` opens a second session on the same connection, pipes the loader script to
`sh -s`, and returns the result as `host_document` on that `ServerResult` (spec: etc-agents.org).

- the script applies the spec's trust check (uid 0, no group/other write) on the host; skipped
  files come back in `skipped_untrusted_files`, never in `content`
- a first command that is a write command is held once (`hostDocumentWriteHold`) when the host
  has trusted content, so the agent reads the document before its first change; the retry runs
- a read failure is logged and never blocks the command; the next command tries again
- "already read" is in memory per scope + user@address:port for 12 h; a gateway restart resets it
- content limit 32 KiB (kept from the start, cut on a rune boundary, `truncated: true`)
- setting `read_host_document` (default true) turns it off per SSH instance
- the rules for the agent travel in `host_document.note`; do not move them into skill prompts

## SSH command policy

Read-only mode (`command_validator.go`) blocks write commands unless the host has
`allow_write_commands` (ad-hoc hosts: `adhoc_allow_write_commands`). On top of it, each SSH tool
instance has an operator policy (`command_policy.go`, `ValidateCommandWithPolicy`) for all its hosts:

- `ssh_allowed_commands` / `ssh_denied_commands`: textarea settings, one pattern per line (`#`
  comments); a JSON array of strings is accepted too. Words match words; `*` in a word matches
  any characters; a lone `*` is one word, or any remaining words when it is last
- order: deny (always, also with write access; matches the start of each simple command after env
  assignments, `sudo` and the program path; `$(...)` and backtick contents are checked too) →
  write access → allow (whole simple command, never one with `$`, a backtick, `<`, `>`, `&`, `(`,
  `)`, `{`, `}` or a backslash) → the
  read-only rules for every part an allow pattern does not cover
- without allow patterns the read-only path is `ValidateCommand` unchanged. A deny is a guard
  rail, not a sandbox: with write access `sh -c` can hide a command
- `connected-tools/SKILL.md` lists both lists for the agent (`extractToolDetails`), and a blocked
  error appends the allow patterns
- an allowed write command is still a write for the host-document hold (`ValidateCommand(cmd,
  false)`): it waits once for the agent to read the host document

## Pull request review tools: gitea.*, github.*

`tools/gitea` (`registry_gitea.go`) and `tools/github` (`registry_github.go`): 7 common tools for
pre-merge review; Gitea also has `list_pull_request_commits` and `merge_pull_request`. `tools/forge` holds what does not depend on the forge API: repo / number / pr_url
arguments and the allowlist (`forge.Resolver`), `max_bytes`, the per-file diff split (renames match
the old path too; quoted paths), `RenderDiff` / `RenderFile` (cut at `max_bytes`, default 50000,
max 200000, with a `[TRUNCATED …]` marker; binary files are not shown). Keep output shapes of the
common tools the same; change shared behaviour in `forge`.

- settings `<forge>_url`, `<forge>_token` (secret), `<forge>_allowed_repos` (textarea: `owner/repo`
  or `owner/*` per line; empty = all the token can read), `<forge>_allow_comments` (default off),
  `<forge>_verify_ssl`, `<forge>_timeout`
- a pull request is `repo` + `number` or `pr_url`; a `pr_url` on another host is refused. The
  allowlist is checked before any request
- `create_pull_request_comment` re-reads `<forge>_allow_comments` from the DB on every call (no cache)

Gitea (Forgejo speaks the same API): `gitea_url` drops a trailing `/api/v1`; `Authorization: token …`;
diff from `pulls/{n}.diff`, files from `/raw/`; listings page by `X-Total-Count` (Gitea may cap the
page size), at most 20 pages; no proxy and no env proxy; redirects are refused.

- `list_pull_request_commits`: sha, author, committer, first message line; `committer_differs: true`
  when the accounts (else the emails, else the names) are not the same, a neutral hint (rebase,
  cherry-pick, web merge). File names only with `include_files` (50 per commit, 1000 per call);
  a commit has no `files` when the server sends no list (`[]` = an empty commit).
  `get_pull_request` has `commits` only when the server returns the count (a returned 0 is kept)
- `merge_pull_request` (`gitea/merge.go`) is off while `gitea_merge_targets` is empty; it re-reads the
  setting from the DB on every call. A target line is `owner/repo:branch [glob ...] [!glob ...]`
  (`**` crosses directories and matches newlines; globs are anchored at the repo root and read as
  runes; `#` starts a comment only at the start of a word, so `release#1` is a branch). Hard gates, in order: target
  listed for the base branch, open, not draft, head equals the full `head_sha` (40/64 hex, no prefix), no hold label
  (`hold`, `on-hold`, `do-not-merge`, `no-auto-merge`, `wip`), mergeable, author is not the token
  user (`GET /user`, token needs `read:user`), every changed path passes the globs, checked on
  both the live `pulls/{n}/files` list (with old paths of renames) and the commits pinned by
  `compare/{merge_base}...{head_sha}` (a pinned rename not in the live list is refused, compare
  has no old path; a live path missing from the pinned commits, e.g. a type change, is refused),
  `gitea_merge_max_files` (10) and `gitea_merge_max_lines` (300; the live counts are checked before
  the compare call), for a target with globs no base-branch rename since the merge base (any
  `renamed`, or a `removed` path the PR changes: the merge would move the edit), no reviewer whose latest
  non-dismissed review is `REQUEST_CHANGES` (an incomplete review list is refused; an empty page before `X-Total-Count` counts as incomplete). State, target,
  head and labels are checked again just before the POST, and the base branch and merge base (and,
  for a target with globs, the base tip) must not have changed; the window between that read and
  the POST needs branch protection on the target branch. The POST sends `head_commit_id`, so Gitea also refuses
  the merge if the head moves after the check (409; Gitea's 409 body is kept, it is also a
  conflict). The branch is never deleted. `reason` goes into the merge commit message, so `style`
  is merge, rebase-merge or squash; a plain `rebase` (fast-forward, no merge commit) is refused

GitHub: `github_url` may be the web or the API URL (`baseURLs`): empty / github.com →
`api.github.com`, `<x>.ghe.com` → `api.<x>.ghe.com`, other hosts → `<url>/api/v3`;
`Authorization: Bearer …`, `X-GitHub-Api-Version`, a `User-Agent`.

- listings follow the `Link` rel="next" header (100 per page, at most 30 pages = GitHub's 3000-file cap)
- diff: `pulls/{n}` with `Accept: application/vnd.github.diff`; on 406 (too large) it is built from
  the files API `patch` fields, with a note
- `get_file`: contents API with `application/vnd.github.raw+json`; a directory gives its listing
- comments: issue comments + reviews + `pulls/{n}/comments` (inline), grouped by review
- search: `/search/issues` with `repo:<o>/<r> is:pr`; query words that widen the search (`repo:`,
  `org:`, `user:`, `owner:`, `is:`, `type:`) are dropped and reported, and items of other repos
  are filtered out
- rate limit errors (403/429 with `X-RateLimit-Remaining: 0` or `Retry-After`) say when to retry
- redirects are followed only on the API host (renamed repositories), at most 3
- proxy: the global proxy when its GitHub switch is on (`proxy_settings.github_enabled`); no env proxy

Upgrade: `services.RenameReservedMCPNamespaces` (API start, before `EnsureToolTypes`) moves an MCP
server with prefix `github` or `gitea` to `<ns>_mcp` (or `_mcp_2`, …) with its managed tool type,
and disables an HTTP connector with that name. The seed looks tool types up by name, so this must
run first.

## Google Drive tool: google_drive.*

`tools/googledrive`, `registerGoogleDriveTools` (`registry_googledrive.go`). Drive search and read
(Docs/Slides → text export, Sheets → CSV per tab through the Sheets API, text files via `alt=media`;
other types are refused with the link), Sheets `sheets_get_values` (no range = tab list),
`sheets_append_rows`, `sheets_update_values`.

- auth: a service-account JSON key (`gdrive_service_account_json`, secret textarea). The gateway
  signs an RS256 JWT (RFC 7523, no Google SDK) and always posts it to
  `https://oauth2.googleapis.com/token`; the key's `token_uri` is ignored, so a key cannot send the
  assertion elsewhere. Optional `gdrive_impersonate_user` = `sub` claim (domain-wide delegation).
  Access tokens are cached per key id + subject + scope until 2 min before expiry
- reads ask for `drive.readonly spreadsheets.readonly`; only writes ask for `spreadsheets`. Writes
  re-read `gdrive_allow_writes` from the DB on every call (default off) and are refused before any
  Google call. Caps: 1000 rows / 50000 cells per write; cells are string, number, bool or null
- access control is Google's own: the service account sees only files shared with its
  `client_email` (Editor for writes). `extractToolDetails` shows that email to the agent
- files/spreadsheets are ids or docs/drive.google.com links (`ParseFileID`; other hosts refused).
  A range without `!` that is not an A1 cell range is a tab name and gets quoted (`NormalizeRange`)
- Google is a fixed public endpoint, so this tool uses the runtime `HTTP(S)_PROXY`
  (`ProxyFromEnvironment`), unlike the other built-in tools; closed networks reach Google through it.
  Redirects only to https, at most 5; Go drops `Authorization` on a cross-host redirect
- outputs are compact JSON; text is cut at `max_bytes` (default 50000, max 200000) with
  `[TRUNCATED …]`; `sheets_get_values` returns `max_rows` rows (default 200, max 5000)

## Git repository mirrors: git_repo

A tool type with **no gateway functions**. The API (`internal/services/git_repo_sync.go`, started
from `main.go`) keeps one shallow mirror per enabled instance at `/akmatori/repos/<logical_name>`
plus `<logical_name>.status.json`; the worker mounts `repos` read-only (compose and Helm) with
`safe.directory=*` and `GIT_OPTIONAL_LOCKS=0`. The settings schema lives in the gateway
(`getGitRepoSchema`) only for the UI form; `connected-tools` gets a hand-written bash example and
the path, branch, window and last error from the status file.

- settings: `git_url` (https, http, ssh, scp-like; no credentials and, for http(s), no user name in it), `git_branch` (empty =
  remote default), `git_auth` none|token|ssh_key, `git_token` / `git_ssh_private_key` (secrets),
  `git_username`, `git_ssh_known_hosts` (empty = accept-new, pinned in the state dir),
  `git_history_days` (30; 0 = newest commit), `git_sync_interval` (300 s, min 60),
  `git_max_size_mb` (2048)
- credentials go only into git's environment (`http.extraHeader` via `GIT_CONFIG_*`, a temporary
  0600 key file in `/akmatori/git-state`), never into the mirror's `.git/config`, which agents can
  read. `git-state` is not mounted into the worker. `GIT_ALLOW_PROTOCOL=https:http:ssh`; URLs
  starting with `-`, `ext::` and `file://` are refused; the remote host must not resolve to
  loopback, link-local or multicast (private ranges are allowed). For http(s) the checked
  addresses are pinned with `http.curloptResolve` and `http.followRedirects=false`, so a later DNS
  answer or a redirect cannot move the fetch; the env proxy (`HTTP(S)_PROXY`, `ALL_PROXY`) is not
  used, so the git host needs direct egress; ssh is checked before the dial only
- a 30 s loop syncs due mirrors one at a time: clone `--depth 1` into a `.tmp-*` dir, then
  `fetch --shallow-since` for the window, then rename; later fetch + `reset --hard`; once a day
  re-apply the window (`git_history_days=0`: every fetch is `--depth=1`), `reflog expire` and
  `gc --prune=now`; a window with no commits in it (idle repo) falls back to the newest commit,
  and a failed trim is recorded in the status and retried. A url/branch/auth change re-clones; a failure
  before the old mirror is removed (DNS, refused address) keeps the old fingerprint in the status, so
  the change is still applied on a later pass;
  over `git_max_size_mb` the mirror is removed and not retried until a setting changes
- the connector badge reads the status file (`gitRepoConnectorStatus`): `synced` (detail: newest
  commit, `observed_at` = last good sync), `stale` (no good sync for 3 intervals + 1 min; the
  interval is written to the status as `interval_sec`, also on a not-due pass after the setting
  changes), `error` (last error; says agents still read the old mirror only while its `.git` is on
  disk; an unreadable status file is an error too), `unknown` before the first sync
- disabled or deleted instances lose their mirror. A directory Akmatori did not create gets a
  status with `unmanaged: true` and is never written to or deleted on any later pass (settings
  change, disable, delete); once the operator removes it, the next pass clones
