---
paths:
  - "**/internal/services/cron_runner.go"
  - "**/internal/services/cron_agent_prompt*"
  - "**/internal/services/incident_service.go"
  - "**/internal/services/skill_*"
  - "**/internal/handlers/api_cron_jobs.go"
  - "**/internal/database/models_cron*"
  - "**/web/src/components/cron/**"
---

# Cron jobs

Cron jobs run on a per-job schedule and always execute as a full agent investigation under the
`cron-agent` system skill. The legacy `oneshot` mode and `description` field are gone.

- every cron tick is request work, never an incident: a `cron` request event, `PrepareRequestScope`
  under `cron-agent`, and a run with `source_kind="cron"` and `source_uuid=<cron_job.uuid>` (see the
  `agent-runs` rule)
- each cron carries its tool access as `tools_enabled` (every enabled connector tool, or none) and
  `builtin_tools` (built-in namespaces); `CronAllowlist` builds the allowlist (see the
  `tool-authorization` rule). A `tools_enabled` run also gets the `connected-tools` skill
- `cron-agent` is a system skill (`IsSystem=true`), exempt from SKILL.md generation; prompt surfaces
  via `skill_prompt_service`
- system crons seed via `seedSystemCronJobs()` with per-seed `Enabled` defaults (`Dreaming` enabled,
  `improvement-evaluator` disabled); existing system rows are left untouched (operator edits survive
  restarts); legacy `memory-curator` rows rename to `Dreaming` in place; `DeleteJob` on a system row
  returns `ErrSystemCronImmutable` (409) — editable, not deletable
- each cron can pick its LLM config: `llm_settings_id` (API `llm_config_id`), NULL = the active config.
  `resolveLLM` reads it at tick time (scheduled, manual and system jobs). A config that is disabled, not
  configured, without a model or gone never fails the tick: the active config runs, with a warning and
  `fallback_from`/`fallback_reason` on the run row (via `RunStart`). Deleting a config sets the column to
  NULL, which is the normal default (no warning). The worker's transient-error fallback still applies on
  top. The output formatter and other one-shot calls stay on the active config
- PUT `llm_config_id`: absent keeps, `null` clears (`api.Nullable`); the response has only id, name,
  provider and model of the config, never the key or base URL
- `post_results` (default true) gates channel posting; when false the tick skips channel/provider
  resolution entirely and records its outcome only on the run row
- crons spawn with ONLY the `cron-agent` root prompt — do NOT wrap the task with
  `executor.PrependGuidance` (incident-triage framed); the task is prefixed only with the current UTC time
- tool-less crons (e.g. `Dreaming`, `tools_enabled=false`) MUST send an explicit allowlist that
  holds only their built-in entries (by default `events`, so a cron can call `events.report_alert`);
  `ToolAllowlist` on `WebSocketMessage` is intentionally NOT `omitempty` — `[]` means reject-all,
  `null` means allow-all
- a cron that finds a problem reports it with `events.report_alert` (see the `events` rule); the
  stable identity (`cron:` + hash of job, alert name, host; `cronAlertIdentity`) makes repeated runs
  update one firing alert; the incident it opens is posted to the job's result channel
  (`ReportChannel`, same resolution as the tick, nothing when `post_results` is off)
- the seeded `Dreaming` cron dedupes `/akmatori/memory/global/` via memory-writer tombstones
- after a successful `improvement-evaluator` system run, `execute` auto-approves that run's proposals of
  the kinds the operator opted in to (none by default; see the `proposals` rule)
- cron expressions are validated at write time (invalid → 400); `CronRunner` survives tick failures,
  recording `LastRunStatus=error` + `LastRunError`
- manual fire is `POST /api/cron-jobs/{uuid}/run`; CRUD reloads the runner without restart

# Root-skill agent runs

`prepareScopeDir(rootSkillName, scope)` in `incident_service.go` writes the AGENTS.md of every
root-skill run (via `SpawnIncidentManager` or `PrepareRequestScope`). New system root skill = seed the skill row in `db.go`, add its prompt constant
alongside `DefaultCronAgentPrompt`, add the `rootSkillName` case to `GetSkillPrompt` /
`UpdateSkillPrompt` / `RegenerateSkillMd` / `RegenerateAllSkillMds` / `rootSkillHeader`.
Current root skills: `incident-manager`, `cron-agent`, `proposal-editor`.

Key files: `internal/services/cron_runner.go` (scheduler, per-cron agent tick, reload-on-CRUD),
`internal/services/incident_service.go` (agent spawning, AGENTS.md generation, root-skill prompts),
`internal/handlers/api_cron_jobs.go`, `web/src/components/cron/` (form/list helpers incl. `post_results`)
