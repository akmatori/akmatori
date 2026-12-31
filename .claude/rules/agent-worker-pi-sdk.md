---
paths:
  - "**/agent-worker/**"
---

# Agent worker

Flow: API sends `new_incident`, `continue_incident`, or `oneshot_llm_request` →
`orchestrator.ts` routes → `agent-runner.ts` creates pi-mono sessions for full investigations,
`oneshot-llm.ts` handles short provider-agnostic completions → results stream back over WebSocket;
session exports land in the worker work dir.

Key files: `orchestrator.ts` (message routing), `agent-runner.ts` (pi-mono session lifecycle),
`oneshot-llm.ts` (single-call LLM helper), `gateway-tools.ts` (tool registration + `gateway_call`),
`tool-output-formatter.ts` (streamed tool formatting).

Session resume is NOT used — Slack and proposal chat start fresh agent sessions per turn.

# SDK notes (`@earendil-works/pi-coding-agent`)

- Versions: pi-coding-agent/pi-ai/pi-agent-core `1.12.0`; the `pi` CLI is
  `node_modules/.bin/pi`. `pi auth check --provider <id>` / `--model <provider>/<id>` (0.84.1) is the
  fastest way to diagnose a provider or model that will not resolve
- `tokens_used` = `turn_end` usage + `compaction_end` `result.usage` (compaction's LLM call is
  invisible to `turn_end`) + `entry_appended` entries of type `usage` (pi's cache warms, kind
  `cache_warm`, and any `pi.appendUsage()` by an extension; #152); the same events also feed input/output/cacheRead/cacheWrite splits and
  `usage.cost.total` (SDK-computed from per-model pricing; 0 for synthesized custom specs) — sent on
  `agent_completed` as `input_tokens`/`output_tokens`/`cache_read_tokens`/`cache_write_tokens`/`cost_usd`
  and persisted per run in the API's `agent_runs` table (keyed by `run_id`; rows survive incident
  retention). Incident-level `tokens_used`/`execution_time_ms` ACCUMULATE across runs; per-run
  numbers live on `agent_runs`. One-shot calls remain untracked
- `PROVIDER_API_KEY_ENV_VARS` (bash scrub) must cover every credential env var pi reads — incl.
  `ANTHROPIC_AUTH_TOKEN` (0.82.1 bearer). A test reads the installed
  `pi-ai/dist/env-api-keys.js` and fails when a pi bump adds a name the list lacks
- **Final response** = `finalAssistantText(session.messages)`: the text of the LAST assistant
  message (pi 1.4.0 rule). Do not use `session.getLastAssistantText()`: since pi 1.6.0 it walks back
  past a failed/aborted/tool-only reply to earlier text, so a failed run would report interim text
  or an answer to an earlier prompt. `stripLeadingThoughts()` drops `<think>` blocks at the start of
  it, also one that is never closed; if nothing is left and the run has no other error, its error is
  `No report: …`
- Tool-argument validation runs on `@earendil-works/pi-schema` (pi 1.5.0), not TypeBox: only plain
  JSON-Schema features apply; validation messages read `- path: missing`
- pi-ai root is core-only: `complete` from `/compat`, `getBuiltinModel` from `/providers/all`; the
  Models API rejects our synthesized custom-provider specs (compat dispatches on `model.api`)
- models.json `apiKey` needs `$ENV_VAR` syntax — bare names are literals (pi 0.79.4+)
- Thinking level `max` (above `xhigh`); list mirrored in worker (agent-runner/types/orchestrator),
  Go (`models_settings.go`, `api_settings_llm.go`), web (types, `LLMSettingsSection.tsx`)
- pi 1.3.0+ pins its internal `@earendil-works/*` deps exactly: bump all three pi packages in one
  commit. pi needs Node ≥ 22.19 (Dockerfile pins `node:22.23-bookworm`)
- `undici`: our direct dependency is pinned to an exact version, `8.14.1`. pi-coding-agent 1.12.0 pins
  `8.12.4`, so the tree has two copies (`npm ls undici`). Both share Node's global dispatcher (same
  `globalThis` symbol), so the proxy works for both; check the symbol in `undici/lib/global.js` on a
  bump. `npm audit --omit=dev` must cover both copies. On a pi bump, match pi's pin if it is not older
  than ours, to get back to one copy. No `overrides` block: with `"undici": "$undici"`, npm could not
  install a new pi (`Unable to resolve reference $undici`)
- Codemode runs at most 2 QuickJS workers per process across all sessions; on 1.4.0–1.12.0 a third script waits
  up to 60 s, then fails. `PI_CODEMODE_MAX_WORKERS` raises the cap — size it before codemode leaves spike
- Never pin pi `0.85.0`: it accidentally shipped internal experimental code; `0.85.1` fixed the SDK imports
- **agentDir ownership.** `/home/agent/.pi/agent` must belong to `agent`. Compose bind-mounts
  `extensions/` into it on top of the `agent_sessions` volume; if the image lacks the directory, Docker
  creates it as root on a FRESH volume. The Dockerfile creates it; volumes created before 2026-10-25
  keep the root dir until `docker exec -u root akmatori-agent chown agent:agent /home/agent/.pi/agent`
- **No subagents.** pi-subagents was removed: runbook and memory search and memory writes are the
  gateway tools `runbooks.*` / `memory.*` called through `gateway_call` (see the
  `memory-and-runbooks` rule). The worker writes no child `settings.json` / `models.json` and puts
  no provider key into `process.env`; `tokens_used` is the parent session only. The gateway client
  sends `X-Run-ID` (the frame's `run_id`) next to `X-Incident-ID`; bash gets `AKMATORI_RUN_ID`
- pi ≥ 1.0.1 ships no `npm-shrinkwrap.json`: pi's transitive deps are pinned by OUR lockfile only. The
  Dockerfile uses `npm ci`, so review the `package-lock.json` diff on every bump
- **Codemode spike** (`AKMATORI_CODEMODE=1`, off by default): adds `createCodemodeExtension({mode:"on",
  models:false})` to `extensionFactories`, `defaultTools: ["+codemode"]` to the in-memory settings, and
  the codemode-only `gateway_fetch` tool (`exposure: "codemode"`, namespace `akmatori`) which calls the
  gateway with `{ inline: true }` so scripts get the COMPLETE result (no 32 KB preview). Scripts run in
  pi's QuickJS sandbox: no fs, no network, no timers. `execute_script` stays registered until the bench
  decides. `tool_execution_*` events of nested calls carry `parentToolCallId`
- **Cache warming: we set `cacheWarming: "streaming"`.** pi 1.5.1 changed the default to `"idle"`,
  which keeps warming for up to 30 min AFTER the run until `session.dispose()` — the worker never
  continues a session and never disposes it, so those warms would be paid for nothing (and land
  after usage counting stops). pi warms only models with `promptCache` AND non-zero prices whose
  expected savings ≥ $0.05: built-in Anthropic models; synthesized specs (cost 0) never warm by
  default, but keep `promptCache` so an operator extension's `cache_warming_decision` still runs.
  `sampling.ts`: when pi sends an output limit below `model.maxTokens` (a 1-token warm, or
  `clampMaxTokensToContext` near a full window), the operator's `max_tokens` may only lower it
- Model catalog drift: `gpt-6-astra-pro` / `-fast` exist only in the OpenRouter / Vercel catalogs, not at
  OpenAI; `gemini-3-pro-preview`, `gemini-2.0-flash`, `meta/llama-3.*` on NIM, and (pi 1.7.0) `o4-mini`,
  `nvidia/llama-3.1-nemotron-70b-instruct` and the Ling 2.6 ids are no longer in pi's catalog (they
  still resolve via the synthesized spec, cost reported as 0; `RETIRED_CATALOG_MODELS` keeps pi
  1.4.0's reasoning flag, limits and effort map for the four ids that 1.7.0 dropped, and pi 1.7.0's
  full spec — prices, image input, cache tiers — for `claude-sonnet-4-5` (+ dated id) and OpenRouter
  `google/gemini-2.5-pro`, dropped in 1.8–1.9). On a bump, diff limits and prices of the ids we
  offer, not only the id list. Ant Ling default is `Ling-3.1-flash`
  (pi's own); `migrateAntLingDefaultModel` moves unconfigured rows off `Ling-2.6-1T`
- **Generated model catalog** (#148): `src/model-catalog.ts` dumps `getBuiltinModels()` of every
  Akmatori provider (limits, prices, `getSupportedThinkingLevels`) plus `RETIRED_CATALOG_MODELS`
  (`src/retired-models.ts`) into `web/src/generated/model-catalog.json` and
  `internal/database/model_catalog.json` (Go `//go:embed`: Codex allow-list, `model_in_catalog`).
  On a pi bump: `npm run gen:catalog` in `agent-worker/`, review the JSON diff (one line per model:
  look for dropped ids and changed limits/prices), then fix what the tests name — curated web ids
  (`llmModelSuggestions.ts`), Go defaults (`defaultModelsPerProvider`, `CodexDefaultModel`). pi's
  built-in models set no `rank`/`label`; the picker order is ours
- **Synthesized spec base URL** (`synthesizedBaseUrl()`). The OpenAI client turns `""` into
  `https://api.openai.com/v1` (Anthropic's into api.anthropic.com), so a catalog miss on
  `ant-ling`/`nvidia`/`openrouter`/`minimax` with no operator base URL sent that provider's key and the
  prompt to another vendor. Now: the SDK's own provider (`openai`, `anthropic`, `google`) keeps `""` —
  the SDK default and its env overrides such as `GOOGLE_GEMINI_BASE_URL` still apply; any other
  provider takes the URL of its catalog models with the same `api`, or `MissingBaseUrlError` is
  thrown before any request. That error never triggers the fallback LLM (one-shot checks it before
  the text classifier, which could match a model id such as `model-503`). Go mirrors it:
  `IsConfigured()` is false for `custom` without a base URL, so such a config cannot be active or
  fallback (`ErrCustomBaseURLRequired`). Test mocks of `getBuiltinModels()` return
  `tests/catalog-fixture.ts`, not `[]`
- Auth/model runtime: `ModelRuntime.create({modelsPath: null, allowModelNetwork: false})` +
  `setRuntimeApiKey(provider, key)` → pass `modelRuntime` to `createAgentSession`; key in-memory only
  (`RuntimeCredentials`, `$`-safe), `modelsPath: null` = parent uses explicit `model`. Since 0.84.0
  the third argument is auth-cancellation options (`{signal}`), NOT catalog-refresh options, so
  `allowModelNetwork: false` at `create()` is the ONLY thing keeping startup offline — verify that
  after any pi bump. The same call can now throw `CredentialSynchronizationError` (credential
  committed, local state did not sync); it sits on every incident's critical path, so
  `setRuntimeApiKeyTolerantly()` swallows exactly that error and rethrows everything else
- `runtimeProviderId()` maps `custom` → `akmatori-custom` (the dedicated slot that avoids clobbering
  an operator's own `providers.custom`) and is the single source of that mapping — use it for the
  model and the credential alike
- **A runtime key is NOT enough for a non-built-in provider.** pi resolves auth through the provider
  *registry*: `Models.getAuth` does `if (!providers.get(id)) return undefined` before it looks at
  credentials, and `setRuntimeApiKey` registers a credential, not a provider. With
  `modelsPath: null` the parent knows only pi's built-ins — every Akmatori provider except `custom`
  — so `custom` failed its first turn with "No API key found for custom" while the key sat unused.
  `ensureProviderAuthResolvable()` probes `getAuth` and calls `registerProvider(id, {baseUrl, api,
  models})` when it misses. Keep the probe: it no-ops for built-ins and self-heals if pi ever ships
  `custom`. One-shot calls never hit this — they pass `apiKey` straight to `complete()` — so this
  class of bug looks like "investigations fail but titles/summaries work"
- Sampling: per-model `temperature`/`top_p`/`top_k`/`max_tokens` on `LLMSettings` (NULL = send
  nothing, the pre-feature behaviour). pi models none of these in the agent loop, so `sampling.ts`
  maps them per-API via `onPayload`, which MUST **chain** `session.agent.onPayload` — never replace
  it, since `createAgentSession` installs its own hook there to dispatch `before_provider_request`.
  Wire fields on `AgentMessage` stay pointers: `omitempty` drops a deliberate `0`. Anthropic rejects
  temperature/top_p/top_k under extended thinking, and the Responses API rejects them under
  reasoning — `sampling.ts` drops them there rather than failing the request
- **Tool output limits** (`tool-output-limit.ts`): `gateway_call` previews ≥ 32 KB, `execute_script`
  cuts at 50 KB, and an always-on `tool_result` extension caps every top-level tool result at 256 KB
  (nested codemode calls skipped). Over-limit text goes to `<workDir>/tool_outputs/`. Reason: one
  tool result stays in context through compaction — a 9.4 MB minified-JS grep line printed by
  `execute_script` broke kimi-k3.1-pro (Moonshot 8 MB cap). Never return a tool result unbounded
- **System prompt.** `DefaultResourceLoader` gets `systemPrompt: AKMATORI_SYSTEM_PROMPT`
  (`system-prompt.ts`) instead of pi's "expert coding assistant" preamble. A custom prompt DROPS pi's
  tool list and every tool's `promptGuidelines`, so tool rules the model needs go into that prompt.
  pi still appends its own sections after ours: `<skills>`, `<cwd>` and (pi 1.9.1) `<model>` ("You are
  powered by the model …"), which pi says makes Qwen4 reason on agent turns
- **Wrong tool calls.** Each of these texts for the model has fixed words, so that a script can count it
  in a transcript; keep the words:
  - `Invalid gateway_call: ` / `Misplaced field: ` (`gateway-call-form.ts`): scripts accept
    `gateway_call(tool_name, args, instance)` and `gateway_call({ tool_name, args, instance })`. A field
    next to `args` is refused, in scripts, in `gateway_call` and in `gateway_fetch`: pi lets unknown
    fields through, and `ssh.execute_command` without `servers` takes the configured hosts instead
  - `Missing await: ` (error) / `Still running: ` (a line after the output) (`script-calls.ts`): a call
    of a gateway function that is still running when the script ends. It is an error when nothing in the
    script waited for it (its own `then` was never called), and a line otherwise, for example for the
    loser of a race. `finish()` stops the requests BEFORE it looks for a pending `await`: the other
    order can still send the request on an open connection. The line is
    kept apart from the error (`ScriptError.note`) and added after the 50 KB limit. Decide by
    `interrupted`, not by the error text, whether our limit or the caller ended the script: a script's own
    error can say "timed out" too. Not reported, for example: a call without `await` that succeeds before
    the script ends, and calls that are running when the script times out or is aborted
  - `Use gateway_call: ` (`tool-not-found-hint.ts`): added to pi's `Tool x.y not found`. An unknown tool
    causes no `tool_result` event, so a `message_end` handler replaces the message. The run log is written
    from `tool_execution_end` and shows pi's text without the hint
- **Provider time limits.** `PROVIDER_TIMEOUT_MS` (10 min, `provider-timeout.ts`) is pi's
  `retry.provider.timeoutMs` and undici's `headersTimeout`/`bodyTimeout`. `proxy.ts` sets the undici limits
  on each request: as options of `EnvHttpProxyAgent` they do not reach an `http://` server behind a proxy
  (undici 8.14.1), and undici's default of 5 min applies
- **Tool results are plain text** (`model-text.ts`): `gateway_call` objects and JSON returned by
  `execute_script` render YAML-like with multi-line strings as blocks, never escaped `\n` JSON
- **OpenRouter attribution.** `resolveModel()` adds `OPENROUTER_ATTRIBUTION_HEADERS` (Akmatori
  `HTTP-Referer`/`X-OpenRouter-Title`) to `model.headers` for provider `openrouter` or an
  `openrouter.ai` base URL; `AKMATORI_OPENROUTER_ATTRIBUTION=0` turns it off. pi's own identity
  attributes to pi.dev; openai-completions/-responses merge `{...identity, ...model.headers}`
  case-SENSITIVELY, so keep pi's exact header spelling or both copies are sent
- **Fallback LLM** (`llm-fallback.ts`, #105): frames may carry `fallback_llm`. After pi's own retries,
  a transient primary error (pi-ai `isRetryableAssistantError` + Node socket codes; never 401/403 or
  context overflow) re-runs the request on the fallback. An empty `stop` whose `rawStopReason` is
  `stop.<native>` with a native reason off pi 1.7.0's clean-stop allowlist (`emptyStopFailure()`)
  counts as such an error: pi 1.9.0 flags only `MALFORMED_RESPONSE`, so OpenRouter upstream failures
  (DeepSeek `insufficient_system_resource`) would otherwise end as an empty success. Agent runs go to a FRESH session
  (`runWithFallback`), but ONLY when the primary attempt ran no side-effect tool (anything outside
  `READ_ONLY_TOOLS`) — a replay could repeat an ssh command. After such a tool `runSession` continues
  in the SAME session (#125), which keeps the record of finished tool calls: `switchSessionModel()`
  (credential, `setModel`, then `setThinkingLevel`, because `setModel` resets the level), the
  fallback's sampling hook, a short continue prompt. If the switch fails, the run keeps the primary's
  error (`noReplayNotice`). A `RunToken` keeps `hasActiveSession()` true across both attempts and
  `ownerCheck` stops a fallback session whose bootstrap raced a cancel/replacement; it is checked
  again right before the continue prompt, because `session.abort()` does nothing on an idle session,
  and on the continuation's `agent_start`/`compaction_start`: pi awaits input handlers and auth before
  it marks a run active, so an abort in that gap is lost. An extension's `ctx.abort()` does not reach the
  token: `agent_settled.aborted` stops the switch or marks the continuation cancelled (the last stop
  reason misses an abort during a retry wait or at `agent_end`). A replaced run (`RunToken.replaced`) can end
  after its replacement, so it does not write the shared `session_export.jsonl`; a cancelled one does.
  pi 1.12.0 facts this needs (`tests/agent-runner-session-fallback.test.ts` runs the real SDK, re-check
  on a bump): `transformMessages` drops errored assistant messages; requests use the base URL of the
  `model` object, not of the registered provider (two `custom` configs share `akmatori-custom`); a
  session keeps ONE runtime, so a Codex fallback makes the primary session start on
  `createCodexRuntime()` with SSE (forced in the runtime's `streamSimple`, because pi's compaction
  requests omit the session's `transport`). One-shot calls via `runOneshotWithFallback`: the primary
  gets 60% of the frame's `timeout_ms` (the Go caller's remaining wait), the fallback the rest. One
  process-wide `primaryBreaker` (3 failures in a row → skip for 5 min → half-open: exactly ONE probe,
  `shouldSkipPrimary` reserves it) serves both paths. Result frames report `llm_provider`/`llm_model`/
  `llm_thinking_level` and, on a switch, `llm_fallback_from`/`llm_fallback_reason`; the API
  re-stamps the `agent_runs` row (`RecordAgentRunFallback`). No `fallback_llm` → old behaviour.
  A Codex primary with no usable ChatGPT token throws `CodexAuthError` before its session exists;
  both paths treat that as fallback-eligible (agent runs: `attemptWithFallback` catches the throw)
- Bash tool stays local (TypeScript variance friction)
- import `typebox` from `typebox`, not `@sinclair/typebox`
- `DefaultResourceLoader` requires `agentDir` (`getAgentDir()` in prod and mocks)
- Provider SDKs are lazy-loaded; akmatori forwards retry/timeout settings
- `compat.forceAdaptiveThinking: true` in synthesized specs for `anthropic-messages` providers
  (`minimax`, Anthropic-compatible endpoints) — extended-thinking wire format