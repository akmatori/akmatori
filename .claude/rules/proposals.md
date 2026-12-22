---
paths:
  - "**/internal/database/models_proposals.go"
  - "**/internal/services/proposal_*"
  - "**/internal/handlers/api_proposals.go"
  - "**/mcp-gateway/internal/tools/proposals/**"
  - "**/web/src/pages/Proposal*"
  - "**/web/src/components/proposals/**"
---

# Self-improving proposals

The `improvement-evaluator` system cron reviews recent incidents + operator feedback and emits
`Proposal` rows (kinds: `runbook_new/update`, `memory_new/update`, `cron_new/update`,
`skill_prompt_update`) via the credential-less `proposals` gateway tool. Operators review them in the
Proposals tab, refine via chat, and approve (the API applies it) or reject. Kinds the operator opted
in to are auto-approved (below).

- statuses: `pending | applying | approved | rejected | apply_failed | superseded`; chat never changes status;
  re-approving `apply_failed` retries
- `ProposalService.Approve` applies through the existing managers (`RunbookManager`,
  `MemoryManager.UpsertByName`, `CronJobManager`, `SkillManager.UpdateSkillPrompt`) — never raw DB
  writes; the `approved` status is written last so a failed apply never yields an approved row
- approve, reject and auto-approve run under `decideMu`, and every transition is an UPDATE
  conditional on the status and `updated_at` that were read. Before the apply the row is claimed as
  `applying`: the gateway then refuses draft edits, and the detail page offers no action and polls.
  `ResetInterrupted` (startup, and the end of every apply) turns a claim without an outcome into
  `apply_failed` ("the apply did not finish"), which only an operator retries. `approved_by` (`operator | auto`) is who made the last
  attempt, also for `apply_failed`/`superseded`; empty on rows from before the column
- approve and reject take the `updated_at` the operator reviewed (optional body; without it the row as
  the request arrives, read before `decideMu`). A row that changed since → 409, so a click on a pending
  proposal never retries an automatic attempt that failed in the meantime
- auto-approve (`proposal_auto_approve.go`): opt-in per kind, `GeneralSettings.ProposalAutoApproveKinds`
  (nil/empty = none, the default). Only `AutoApprovableProposalKinds()` = the memory and runbook kinds;
  `cron_*` and `skill_prompt_update` always need an operator. The list is hard-coded and checked in the
  settings API (400) AND before each apply. One trigger: `CronRunner.execute` after `FinishRun` stored a
  successful run of the system `improvement-evaluator` job (`is_system` + name), for proposals with
  that run's `evaluation_run_uuid`; no sweep. `created_by=evaluator` is no proof of origin: the gateway
  stamps it on every `proposals.create`. At most 5 attempts per run, oldest first; `apply_failed` is
  never retried. The settings are read again under `decideMu` before each attempt. After the attempts
  `RefreshAfterMemoryChange` runs again, because `FinishRun` refreshed SKILL.md before the writes
- the settings form sends `proposal_auto_approve_changes` (`{kind: bool}`), never the whole list, so a
  stale page cannot restore a kind; `generalSettingsMu` serializes the PUT's read-change-save. GET and
  PUT return the effective (allowlisted) list
- an operator chat message moves the proposal's `updated_at` in the transaction that stores it, so a
  concurrent approve loses its claim; on a decided proposal it is refused (409)
- auto-approve leaves a proposal `pending` when it cites no incident, was edited or discussed
  (`updated_at` after `created_at`, or a chat or chat message exists), its snapshot is unreadable or
  misses a field, or another runbook has the title (trimmed, any case). Memory kinds also
  when `MemoryGenerationEnabled` is off, the target is protected, a `memory_new` name is taken, the
  scope is not global or a non-system skill, or the name starts with `file-`
- staleness: gateway captures `current_snapshot` at create (runbook/memory/cron); skill prompts
  backfilled lazily by the API on first list/get (disk-only in the API container); approve compares
  live vs snapshot, mismatch → `superseded` + `ErrProposalStale` (409)
- `skill_prompt_update` targets non-system skills ONLY (enforced at gateway create AND apply —
  `UpdateSkillPrompt` silently no-ops for system skills); `cron_new` applies `Enabled=false`, no channel
- proposal chat = fresh `StartIncident` per turn on the same request scope (`chat_incident_uuid`
  holds the scope; runs have `source_kind="proposal"`, root skill `proposal-editor`; chat status =
  newest run status), NEVER `ContinueIncident`; proposal state + transcript rebuilt into
  each task; transcript in `proposal_chat_messages` written by the handler; allowlist =
  `ChatToolAllowlist()` (incidents+proposals; non-nil empty on failure); no `executor.PrependGuidance`
- `SeedImprovementEvaluatorCron()` seeds `tools_enabled=false` + built-ins `incidents`, `proposals`
  (and the defaults); seeds disabled, same preserve-edits/shadow-check semantics as `SeedSystemCronJobs`
- cron proposal content is `{name, schedule, prompt, tools_enabled?, builtin_tools?}`; the gateway
  refuses the legacy `tool_logical_names`, the API translates pending legacy rows on read (see the
  `tool-authorization` rule). A `cron_update` without `tools_enabled` leaves the tool access alone
- gateway `proposals.create` dedups pending rows (kind+target_ref, or kind+title for `*_new`) and
  drops hallucinated `source_incident_uuids`; `proposals` is built-in + credentialless
- an operator who approves a `memory_*` proposal takes ownership (`UpsertByName` with
  `created_by=operator`): the memory becomes protected from agent writes. An auto-approve has agent
  rights only: `CreateMemory` with `created_by=agent`, or `UpdateAgentMemory`, which sets
  `created_by=agent`, keeps `updated_at` when the contents are unchanged, and has the protection and the row version that was read in its WHERE; a memory that changed after the staleness check makes
  the proposal `superseded`. An auto-approved `runbook_update` is the same: `UpdateRunbookIfUnchanged` has
  the snapshot's title and content in its WHERE. It and `CreateRunbookIfTitleFree` check the title again
  under `RunbookService.writeMu`, which every runbook create and update holds; a title taken in the
  meantime makes the proposal `apply_failed`. Proposal chat gets the
  runbooks/memory built-ins for reading; the gateway refuses `memory.write`/`memory.delete` from
  proposal runs
- incident feedback UI posts to `POST /api/incidents/{uuid}/feedback`; feedback memories feed the
  next evaluator run

Key files: `internal/database/models_proposals.go`, `internal/services/proposal_service.go`,
`internal/services/proposal_auto_approve.go`, `web/src/components/proposals/AutoApproveSettings.tsx`,
`internal/handlers/api_proposals.go`, `mcp-gateway/internal/tools/proposals/`,
`web/src/pages/Proposals.tsx` + `ProposalDetail.tsx`
