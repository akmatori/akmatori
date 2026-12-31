package services

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/akmatori/akmatori/internal/api"
	"github.com/akmatori/akmatori/internal/database"
	"github.com/akmatori/akmatori/internal/messaging"
	"github.com/google/uuid"
	"github.com/robfig/cron/v3"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ErrCronJobNotFound is returned by CronRunner lookups when no CronJob row
// matches the supplied UUID. Surfacing a typed error lets handlers translate
// it to 404 without leaking GORM into the handler layer.
var ErrCronJobNotFound = errors.New("cron job not found")

// ErrInvalidCronSchedule is returned when a write-time schedule fails to parse
// against the standard 5-field crontab grammar (m h dom mon dow). The error
// message includes the parser's failure so the UI can surface it to operators.
var ErrInvalidCronSchedule = errors.New("invalid cron schedule")

// ErrChannelNotPostable is returned when a cron job or alert source tries to
// reference a Channel without the CanPost capability. Catching this at write
// time gives a clean validation error rather than a silent fall-through at
// fire time. Mirrors CLAUDE.md's "CanPost / CanListen capability flags gate
// which triggers may reference a channel" rule.
var ErrChannelNotPostable = errors.New("channel cannot be used for outbound posts (CanPost=false)")

// ErrSystemCronImmutable is returned from DeleteJob when the target row is a
// seeded system cron (IsSystem=true). System rows can be disabled but not
// deleted so dreaming-style maintenance jobs (memory-curator, future REM/deep
// phases) survive operator pruning. Surfacing a typed error lets the API map
// it to 409 without leaking schema details.
var ErrSystemCronImmutable = errors.New("system cron jobs cannot be deleted")

// ErrLLMConfigNotFound is returned when a cron job references an LLM config
// that does not exist; the API maps it to 400.
var ErrLLMConfigNotFound = errors.New("LLM config not found")

// cronChannelPostTimeout caps how long the outbound provider call can block
// the tick goroutine. A hung Slack API call (network outage, rate limit) would
// otherwise pin the per-job goroutine indefinitely; capping at 30s keeps the
// runner ticking and surfaces a clear LastRunError when the provider stalls.
const cronChannelPostTimeout = 30 * time.Second

// cronProviderResolveDefault is the messaging provider consulted when a cron
// job's Channel cannot be loaded — keeps ticks falling back to the workspace
// default rather than crashing the runner.
const cronProviderResolveDefault = database.MessagingProviderSlack

// CronJobUpdate is the patch shape applied to UpdateJob. Pointer fields make
// partial updates explicit so the handler can submit just the operator-edited
// columns rather than re-sending the entire row.
//
// BuiltinTools is a pointer to a slice so the handler can distinguish
// "leave built-ins alone" (nil) from "replace with empty list" (&[]string{}).
//
// LLMConfigID has the same three cases: not Set leaves the config alone, a nil
// Value goes back to the active config, a Value picks that config.
type CronJobUpdate struct {
	Name         *string
	Schedule     *string
	Prompt       *string
	ChannelUUID  *string
	Enabled      *bool
	PostResults  *bool
	ToolsEnabled *bool
	BuiltinTools *[]string
	LLMConfigID  api.Nullable[uint]
}

// CronJobTools is the tool access of a new cron job (see the
// tool-authorization rule): ToolsEnabled grants every enabled connector tool,
// BuiltinTools the named built-ins. A nil BuiltinTools means
// DefaultCronBuiltinTools.
type CronJobTools struct {
	ToolsEnabled bool
	BuiltinTools []string
}

// ErrUnknownBuiltinTool is returned for a builtin_tools name that is not a
// built-in namespace; the API maps it to 400.
var ErrUnknownBuiltinTool = errors.New("unknown built-in tool")

// normalizeCronBuiltinTools validates a builtin_tools list.
func normalizeCronBuiltinTools(names []string) (database.StringList, error) {
	out, bad, ok := NormalizeBuiltinTools(names)
	if !ok {
		return nil, fmt.Errorf("%w %q (valid: %s)", ErrUnknownBuiltinTool, bad, strings.Join(BuiltinToolNamespaces, ", "))
	}
	return database.StringList(out), nil
}

// cronScheduler is the slice of robfig/cron/v3.*Cron the runner depends on so
// tests can swap a fake (or a no-op) without touching real wall-clock time.
type cronScheduler interface {
	AddFunc(spec string, cmd func()) (cron.EntryID, error)
	Remove(id cron.EntryID)
	Entry(id cron.EntryID) cron.Entry
	Start()
	Stop() context.Context
}

// CronRunner owns the in-process cron scheduler and exposes the CronManager
// surface for the HTTP API. The scheduler is started in main() and runs for
// the lifetime of the process; CRUD calls re-register entries so changes take
// effect immediately without an API restart.
//
// Field ordering: ChannelManager + ProviderRegistry are wired before Start so
// the tick path can resolve channels at fire time (operators may rename or
// reassign channels while the runner is live). SkillIncidentManager +
// IncidentRunner drive the agent path: leaving them nil makes ticks surface
// a clean "agent runner not wired" LastRunError rather than crashing.
type CronRunner struct {
	db        *gorm.DB
	channels  ChannelManager
	registry  ProviderRegistry
	skills    SkillIncidentManager
	runner    IncidentRunner
	scheduler cronScheduler
	parser    cron.Parser
	formatter *ResponseFormatter
	events    *EventService
	proposals ProposalAutoApprover

	mu       sync.Mutex
	entries  map[uint]cron.EntryID // cronJob.ID -> scheduler entry
	started  bool
	stopFn   context.CancelFunc
	inflight sync.WaitGroup // tracks ticks dispatched by RunNow so tests + Stop can join
}

// NewCronRunner constructs a CronRunner bound to the global DB and supplied
// dependencies. The scheduler is created in standard (5-field) parse mode so
// "*/2 * * * *" works without seconds.
func NewCronRunner(channels ChannelManager, registry ProviderRegistry, skills SkillIncidentManager, runner IncidentRunner) *CronRunner {
	return newCronRunnerWithDeps(database.GetDB(), channels, registry, skills, runner, cron.New())
}

// SetResponseFormatter wires the formatting-rule formatter into cron
// finalization. Optional: a nil formatter leaves cron output raw.
func (r *CronRunner) SetResponseFormatter(f *ResponseFormatter) {
	r.formatter = f
}

// SetEventService wires event recording: every tick is stored as a request
// event linked to its run. Optional.
func (r *CronRunner) SetEventService(e *EventService) {
	r.events = e
}

// SetProposalAutoApprover wires the proposal auto-approve that follows a
// successful improvement-evaluator run. Optional: nil leaves every proposal
// pending.
func (r *CronRunner) SetProposalAutoApprover(a ProposalAutoApprover) {
	r.proposals = a
}

// newCronRunnerWithDeps is the test seam: injects the DB, the scheduler, and
// the dependencies so unit tests can drive the runner without touching the
// global DB / wall-clock cron.
func newCronRunnerWithDeps(db *gorm.DB, channels ChannelManager, registry ProviderRegistry, skills SkillIncidentManager, runner IncidentRunner, scheduler cronScheduler) *CronRunner {
	return &CronRunner{
		db:        db,
		channels:  channels,
		registry:  registry,
		skills:    skills,
		runner:    runner,
		scheduler: scheduler,
		parser:    cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow),
		entries:   map[uint]cron.EntryID{},
	}
}

// Start loads every enabled CronJob row, registers each in the scheduler, and
// begins ticking. Calling Start more than once is a no-op so main() can
// safely defer cancellation without worrying about double-start.
//
// The returned context is used only for cancellation: when the supplied
// parent is cancelled (or Stop is called), the scheduler is stopped and the
// runner stops firing ticks. Existing in-flight ticks are not interrupted —
// they complete on their own and write their LastRunStatus row.
func (r *CronRunner) Start(parent context.Context) error {
	r.mu.Lock()
	if r.started {
		r.mu.Unlock()
		return nil
	}
	// Claim the started slot before releasing the lock so a concurrent caller
	// that also observed started==false cannot proceed past this point.
	r.started = true
	r.mu.Unlock()

	// Load after claiming started. If the DB load fails we reset started so a
	// subsequent call can retry, rather than leaving the runner in a
	// half-started state where Start is a no-op but the scheduler never ticks.
	var jobs []database.CronJob
	if err := r.db.Where("enabled = ?", true).Find(&jobs).Error; err != nil {
		r.mu.Lock()
		r.started = false
		r.mu.Unlock()
		return fmt.Errorf("load cron jobs: %w", err)
	}

	for _, job := range jobs {
		if err := r.register(job); err != nil {
			slog.Warn("failed to register cron job", "uuid", job.UUID, "err", err)
			continue
		}
	}

	r.scheduler.Start()

	ctx, cancel := context.WithCancel(parent)
	r.mu.Lock()
	r.stopFn = cancel
	r.mu.Unlock()

	go func() {
		<-ctx.Done()
		r.Stop()
	}()
	return nil
}

// Stop halts the scheduler. Safe to call multiple times.
func (r *CronRunner) Stop() {
	r.mu.Lock()
	if !r.started {
		r.mu.Unlock()
		return
	}
	r.started = false
	stop := r.stopFn
	r.stopFn = nil
	r.mu.Unlock()
	if stop != nil {
		stop()
	}
	r.scheduler.Stop()
}

// register adds (or replaces) a scheduler entry for the supplied job. Holds
// the runner lock so concurrent reloads do not double-register.
func (r *CronRunner) register(job database.CronJob) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.registerLocked(job)
}

func (r *CronRunner) registerLocked(job database.CronJob) error {
	// Replace any prior entry for this job. Safe even when absent.
	if prior, ok := r.entries[job.ID]; ok {
		r.scheduler.Remove(prior)
		delete(r.entries, job.ID)
	}
	if !job.Enabled {
		return nil
	}
	schedule, err := r.parser.Parse(job.Schedule)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidCronSchedule, err)
	}
	jobID := job.ID
	entry, err := r.scheduler.AddFunc(job.Schedule, func() {
		r.fire(jobID)
	})
	if err != nil {
		return fmt.Errorf("schedule cron job: %w", err)
	}
	r.entries[job.ID] = entry

	// Update NextRunAt so the API can render the next firing time without
	// having to re-parse the schedule on every read. Use the scheduler's
	// Schedule.Next so the value matches what robfig/cron will actually fire.
	next := schedule.Next(time.Now())
	if err := r.db.Model(&database.CronJob{}).Where("id = ?", job.ID).Update("next_run_at", next).Error; err != nil {
		slog.Warn("failed to update next_run_at", "id", job.ID, "err", err)
	}
	return nil
}

// Reload re-registers a job after CRUD. It is safe to call with a job that no
// longer exists (Delete path) — the existing entry is removed and no new one
// is added.
func (r *CronRunner) Reload(jobID uint) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	var job database.CronJob
	err := r.db.First(&job, jobID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		if prior, ok := r.entries[jobID]; ok {
			r.scheduler.Remove(prior)
			delete(r.entries, jobID)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("reload cron job %d: %w", jobID, err)
	}
	return r.registerLocked(job)
}

// fire executes a single tick for the supplied job ID. Reloads the row each
// time so an in-flight edit (channel change, prompt change, disable) takes
// effect on the very next firing. Preloads the per-cron tool allowlist
// (Tools.ToolType) so execute() does not have to re-query the join during
// the hot path.
func (r *CronRunner) fire(jobID uint) {
	var job database.CronJob
	if err := r.db.Preload("Channel.Integration").First(&job, jobID).Error; err != nil {
		slog.Warn("cron tick: job vanished", "id", jobID, "err", err)
		return
	}
	if !job.Enabled {
		return
	}
	r.execute(&job)
}

// RunNow fires a manual tick for the supplied UUID. Returns ErrCronJobNotFound
// when the row is absent so the handler can surface a 404. The actual tick
// runs in a detached goroutine so the HTTP caller does not block on a
// multi-minute agent investigation; tick results land on the row via
// recordResult and operators can poll LastRunStatus / LastRunError for the
// outcome.
func (r *CronRunner) RunNow(uuidStr string) error {
	var job database.CronJob
	err := r.db.Preload("Channel.Integration").Where("uuid = ?", uuidStr).First(&job).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrCronJobNotFound
		}
		return fmt.Errorf("load cron job %s: %w", uuidStr, err)
	}
	r.inflight.Add(1)
	go func() {
		defer r.inflight.Done()
		r.execute(&job)
	}()
	return nil
}

// WaitForInflight blocks until every tick previously dispatched by RunNow has
// completed. Production callers do not need this; tests use it as a sync point
// because RunNow is fire-and-forget.
func (r *CronRunner) WaitForInflight() {
	r.inflight.Wait()
}

// execute runs a single cron tick through the full cron-agent system skill.
// The flow mirrors handlers/alert_processor.go but is deliberately stripped
// down: there is no Slack typing controller, progress streamer, or
// summarizer to budget — a cron tick posts a single fresh message to the
// configured channel when the run finishes. A tick is request work, never an
// incident: provenance is recorded on the run row via source_kind="cron" +
// source_uuid=<cron_job.uuid>, and on the tick's request event.
//
// Failure modes are all captured as LastRunError so operators can debug
// without tailing API logs: missing dependencies, channel/provider
// resolution, worker disconnect, agent worker errors, and provider posting
// errors each fall into a distinct branch. Anything that crashes the agent
// run records LastRunStatus=error rather than propagating up — the runner
// must survive a misbehaving tick.
//
// Tool allowlist is per-cron (CronAllowlist): every enabled connector tool
// when tools_enabled, plus the job's builtin_tools. A dreaming-style
// maintenance cron ships with tools_enabled=false.
func (r *CronRunner) execute(job *database.CronJob) {
	if r.channels == nil || r.registry == nil {
		r.recordResult(job, database.CronJobRunStatusError, "cron runner is missing channel/provider wiring")
		return
	}
	if r.skills == nil || r.runner == nil {
		r.recordResult(job, database.CronJobRunStatusError, "cron runner is missing agent runner wiring")
		return
	}

	// Channel/provider resolution is only required when the cron posts its
	// results. Post-less crons (PostResults=false) run the agent and record
	// the outcome on the run row only, so a missing channel or
	// provider must not block them.
	var channel *database.Channel
	var provider messaging.Provider
	if job.PostResults {
		var err error
		channel, err = r.resolveChannel(job)
		if err != nil {
			r.recordResult(job, database.CronJobRunStatusError, err.Error())
			return
		}
		provider, err = r.registry.Get(channel.Integration.Provider)
		if err != nil {
			r.recordResult(job, database.CronJobRunStatusError, fmt.Sprintf("provider unavailable: %v", err))
			return
		}
	}
	if !r.runner.IsWorkerConnected() {
		r.recordResult(job, database.CronJobRunStatusError, "agent worker not connected")
		return
	}

	// A cron tick is request work, never an incident: only alerts open
	// incidents. The tick is a request event by source (no LLM
	// classification); when the run finds a problem it reports an alert
	// event of its own (events.report_alert). The run row carries
	// source_kind=cron and source_uuid=<cron_job.uuid> so the run links back
	// to this scheduled job. The root skill is "cron-agent" so the generated
	// AGENTS.md carries the scheduled-task framing.
	var eventUUID string
	if r.events != nil {
		eventUUID = r.events.Record(context.Background(), EventInput{
			SourceKind: database.EventSourceCron,
			SourceUUID: job.UUID,
			SourceType: "cron",
			Title:      fmt.Sprintf("Cron: %s", job.Name),
			Summary:    job.Prompt,
		}, SourceEventVerdict(database.EventKindRequest)).UUID
	}
	scopeUUID, _, err := r.skills.PrepareRequestScope(cronAgentSkillName, eventUUID)
	if err != nil {
		r.recordResult(job, database.CronJobRunStatusError, fmt.Sprintf("prepare run: %v", err))
		return
	}
	llmSettings, fallbackFrom, fallbackReason := r.resolveLLM(job)
	runID, err := r.skills.BeginRun(RunStart{
		ScopeUUID:      scopeUUID,
		EventUUID:      eventUUID,
		SourceKind:     database.IncidentSourceKindCron,
		SourceUUID:     job.UUID,
		RootSkill:      cronAgentSkillName,
		FallbackFrom:   fallbackFrom,
		FallbackReason: fallbackReason,
	})
	if err != nil {
		r.recordResult(job, database.CronJobRunStatusError, fmt.Sprintf("begin run: %v", err))
		return
	}

	// Only the cron-agent root skill is enabled for the run. The global
	// enabled-skills set (incident-manager + operator skills) is intentionally
	// NOT forwarded — a scheduled cron run should not pick up the alert-driven
	// incident-manager prompt nor inherit unrelated operator skills.
	skillNames := []string{cronAgentSkillName}
	if job.ToolsEnabled {
		// The tool list and examples for the connector tools.
		skillNames = append(skillNames, ConnectedToolsSkillName)
	}
	toolAllowlist := CronAllowlist(r.db, job)

	taskHeader := fmt.Sprintf("Cron Investigation: %s\nSchedule: %s\n\n--- Execution Log ---\n\n", job.Name, job.Schedule)

	// Async result handling — matches alert_processor.go pattern. closeOnce
	// guards the done channel so a stray OnError after OnCompleted does not
	// double-close.
	done := make(chan struct{})
	var closeOnce sync.Once
	var response string
	var sessionID string
	var hasError bool
	var supersededFlag atomic.Bool
	var errorMsg string
	var lastStreamedLog string

	callback := IncidentCallback{
		OnOutput: func(output string) {
			lastStreamedLog += output
			if err := r.skills.UpdateRunLog(runID, taskHeader+lastStreamedLog); err != nil {
				slog.Warn("cron agent: failed to update run log", "run", runID, "err", err)
			}
		},
		OnCompleted: func(sid, output string, _ int, _ int64) {
			sessionID = sid
			response = output
			closeOnce.Do(func() { close(done) })
		},
		OnError: func(em string) {
			hasError = true
			errorMsg = em
			response = fmt.Sprintf("Error: %s", em)
			closeOnce.Do(func() { close(done) })
		},
		OnSuperseded: func() {
			supersededFlag.Store(true)
			closeOnce.Do(func() { close(done) })
		},
	}

	// Do NOT wrap with executor.PrependGuidance: that helper is incident-triage
	// framed ("Original alert text", "Please help with the following incident
	// or request"), and it makes runbook + memory search MANDATORY. The
	// cron-agent system prompt (DefaultCronAgentPrompt) deliberately reframes
	// the agent as "not triaging an incident" and treats recall as optional —
	// the seeded memory-curator cron, for example, has no infrastructure tools
	// and no incident framing to lean on. Prepend only the current UTC time so
	// the model can reason about scheduling without inheriting the alert SOP.
	// Include the Unix timestamp as well: models reliably subtract from an
	// epoch (now - 86400 for "last 24h") but frequently miscompute an absolute
	// calendar date into epoch seconds by hand, which silently produces the
	// wrong query window for time-scoped tools like incidents.list.
	now := time.Now().UTC()
	taskWithTime := fmt.Sprintf("Current time: %s (Unix timestamp: %d)\n\n%s",
		now.Format("2006-01-02 15:04:05 UTC"), now.Unix(), job.Prompt)
	if _, err := r.runner.StartIncident(scopeUUID, runID, taskWithTime, llmSettings, skillNames, toolAllowlist, callback); err != nil {
		errStr := fmt.Sprintf("start run: %v", err)
		if updateErr := r.skills.FinishRun(runID, RunOutcome{Failed: true, FullLog: taskHeader, Response: errStr}); updateErr != nil {
			slog.Warn("cron agent: failed to record run start error", "run", runID, "err", updateErr)
		}
		r.recordResult(job, database.CronJobRunStatusError, errStr)
		return
	}

	<-done

	// A superseded run hands ownership to the replacement; exit silently so
	// the replacement run owns the DB finalize + channel post.
	if supersededFlag.Load() {
		slog.Info("cron agent: run superseded; leaving finalization to the new run", "run", runID)
		return
	}

	// Claim ownership of finalization. A newer Start/Continue that arrived
	// between OnCompleted and here invalidates this run — return without
	// touching the DB or posting to the channel.
	if !r.runner.ReleaseRun(scopeUUID, runID) {
		slog.Info("cron agent: run displaced during finalization", "run", runID)
		return
	}

	fullLog := taskHeader + lastStreamedLog
	if response != "" {
		fullLog += "\n\n--- Final Response ---\n\n" + response
	}

	// Apply the first matching formatting rule before persistence and the
	// channel post. Passthrough when no rule matches (crons historically
	// post raw output) or the formatter is unwired; full_log keeps the raw
	// response either way. The reasoning log is not passed: for a cron report
	// it is mostly tool output, which only makes the formatter call slower.
	formattedResponse := response
	if !hasError && response != "" && r.formatter != nil {
		var channelUUID string
		if channel != nil {
			channelUUID = channel.UUID
		}
		formattedResponse = r.formatter.FormatForFlow(context.Background(), response, "",
			BuildFormatFlow(runID, channelUUID))
	}

	if err := r.skills.FinishRun(runID, RunOutcome{Failed: hasError, SessionID: sessionID, FullLog: fullLog, Response: formattedResponse}); err != nil {
		slog.Warn("cron agent: failed to store run result", "run", runID, "err", err)
	} else if !hasError {
		r.autoApproveProposals(job, scopeUUID)
	}

	// Post the final summary to the cron's channel as a fresh message. On
	// error, surface the failure into the channel so operators see the cron
	// tick failed without having to open the run. Post-less crons skip
	// this entirely — the run row is their only output surface.
	if job.PostResults {
		body := formatCronAgentMessage(job, formattedResponse, hasError, errorMsg)
		postCtx, cancel := context.WithTimeout(context.Background(), cronChannelPostTimeout)
		defer cancel()
		if _, err := provider.PostMessage(postCtx, channel, body); err != nil {
			r.recordResult(job, database.CronJobRunStatusError, fmt.Sprintf("post message: %v", err))
			return
		}
	}
	if hasError {
		r.recordResult(job, database.CronJobRunStatusError, errorMsg)
		return
	}
	r.recordResult(job, database.CronJobRunStatusOK, "")
}

// autoApproveProposals applies the proposals of a successful
// improvement-evaluator run that the operator's policy allows. Only the seeded
// system job qualifies: any cron with the proposals built-in can create
// proposals, and the gateway stamps them all created_by=evaluator. A failure
// is logged and never fails the tick.
func (r *CronRunner) autoApproveProposals(job *database.CronJob, scopeUUID string) {
	if r.proposals == nil || !job.IsSystem || job.Name != database.ImprovementEvaluatorCronName {
		return
	}
	if err := r.proposals.AutoApproveRun(context.Background(), scopeUUID); err != nil {
		slog.Warn("cron agent: proposal auto-approve failed", "scope", scopeUUID, "err", err)
	}
}

// formatCronAgentMessage renders the channel-bound summary for an agent-mode
// cron tick. On error the body still gets a header so the channel reader sees
// which cron failed; on success it carries the agent's final response. The
// body is provider-neutral Markdown (the provider renders it for its platform
// and enforces its own size limit); it is still byte-capped here so a runaway
// agent transcript cannot flood a channel with many split messages, and the
// truncation suffix tells the operator their output was clipped.
func formatCronAgentMessage(job *database.CronJob, response string, hasError bool, errorMsg string) string {
	name := strings.TrimSpace(job.Name)
	if name == "" {
		name = "Scheduled investigation"
	}
	if hasError {
		msg := strings.TrimSpace(errorMsg)
		if msg == "" {
			msg = "Investigation failed"
		}
		return capCronMessageBytes(fmt.Sprintf("**%s**  \nInvestigation failed: %s", name, msg))
	}
	body := strings.TrimSpace(response)
	if body == "" {
		body = "Investigation completed (no output)"
	}
	return capCronMessageBytes(fmt.Sprintf("**%s**  \n%s", name, body))
}

// resolveLLM returns the LLM config of a tick: the job's own config, or the
// active config when the job has none. A job config that cannot run (gone,
// disabled, not configured, no model) does not fail the tick: the active config
// is used, and fallbackFrom + fallbackReason say what was replaced and why, for
// the run row.
func (r *CronRunner) resolveLLM(job *database.CronJob) (llm *LLMSettingsForWorker, fallbackFrom, fallbackReason string) {
	if job.LLMSettingsID != nil {
		id := *job.LLMSettingsID
		fallbackFrom = fmt.Sprintf("config #%d", id)

		var own database.LLMSettings
		err := r.db.First(&own, id).Error
		// IsConfigured accepts a blank model, but the worker would replace it
		// with its own default, which may not exist at the job's provider.
		hasModel := strings.TrimSpace(own.Model) != ""
		// It also accepts a blank API key, and the worker does not fall back on
		// authentication errors. A Codex subscription has no key.
		hasKey := own.Provider == database.LLMProviderOpenAICodex || strings.TrimSpace(own.APIKey) != ""
		if err == nil && hasModel {
			if llm := BuildLLMSettingsForWorker(&own); llm != nil && hasKey {
				return llm, "", ""
			}
			fallbackFrom = fmt.Sprintf("%s/%s", own.Provider, own.Model)
		}
		var problem string
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			problem = fmt.Sprintf("#%d no longer exists", id)
		case err != nil:
			problem = fmt.Sprintf("#%d could not be loaded", id)
		case !own.Enabled:
			problem = fmt.Sprintf("%q is disabled", own.Name)
		case !hasModel:
			problem = fmt.Sprintf("%q has no model", own.Name)
		default:
			problem = fmt.Sprintf("%q is not fully configured", own.Name)
		}
		fallbackReason = fmt.Sprintf("cron job LLM config %s; using the active config instead", problem)
		slog.Warn("cron tick: job LLM config not usable, using the active config",
			"uuid", job.UUID, "name", job.Name, "llm_config_id", id, "reason", fallbackReason, "err", err)
	}
	if active, err := database.GetLLMSettings(); err == nil && active != nil {
		llm = BuildLLMSettingsForWorker(active)
	}
	return llm, fallbackFrom, fallbackReason
}

// resolveChannel returns the Channel the supplied cron job should post into.
// The explicit ChannelID wins as long as the channel and its integration are
// both enabled and the channel can post; otherwise we fall back to the
// per-provider default so a disabled or non-posting channel does not silently
// black-hole the message. Matches the semantics of
// ChannelService.ResolveForAlertSource for the outbound-alert path.
//
// Fallback provider selection: prefer the explicit channel's Integration
// provider when the cron job referenced one (so a disabled Telegram channel
// falls back to the Telegram default, not Slack). When no explicit channel is
// referenced at all, default to Slack since that is the operator's most
// common configuration.
func (r *CronRunner) resolveChannel(job *database.CronJob) (*database.Channel, error) {
	if ch := r.usableExplicitChannel(job); ch != nil {
		return ch, nil
	}
	fallbackProvider := cronProviderResolveDefault
	if explicit := r.loadExplicitChannelAny(job); explicit != nil && explicit.Integration.Provider != "" {
		fallbackProvider = explicit.Integration.Provider
	}
	ch, err := r.channels.ResolveDefault(fallbackProvider)
	if err != nil {
		if errors.Is(err, ErrChannelNotFound) {
			return nil, fmt.Errorf("no channel configured for cron job and no default available")
		}
		return nil, err
	}
	return ch, nil
}

// ReportChannel returns the channel where an alert that a run of this cron
// job reported (events.report_alert) is posted: the same channel the job
// posts its results to. Nil when the job does not post results, is gone, or
// has no usable channel; the incident then shows in the UI only.
func (r *CronRunner) ReportChannel(jobUUID string) *database.Channel {
	job, err := r.GetJobByUUID(jobUUID)
	if err != nil || !job.PostResults || r.channels == nil {
		return nil
	}
	ch, err := r.resolveChannel(job)
	if err != nil {
		slog.Info("cron report: no channel to post the alert", "cron_job_uuid", jobUUID, "err", err)
		return nil
	}
	return ch
}

// loadExplicitChannelAny returns the cron's explicit Channel regardless of
// whether it is currently usable for posting. Used by resolveChannel to learn
// the operator's intended provider when falling back to that provider's
// workspace default. Nil return means no explicit channel was configured.
func (r *CronRunner) loadExplicitChannelAny(job *database.CronJob) *database.Channel {
	switch {
	case job.Channel != nil && job.Channel.ID != 0:
		return job.Channel
	case job.ChannelID != nil:
		ch, err := r.loadChannelByID(*job.ChannelID)
		if err != nil {
			return nil
		}
		return ch
	}
	return nil
}

// usableExplicitChannel returns the cron's explicit Channel when present AND
// usable for outbound posting. A nil return signals the caller to fall back to
// the workspace default; a non-recoverable DB error returns nil here too
// (resolveChannel will surface ResolveDefault's error in that case).
func (r *CronRunner) usableExplicitChannel(job *database.CronJob) *database.Channel {
	var candidate *database.Channel
	switch {
	case job.Channel != nil && job.Channel.ID != 0:
		candidate = job.Channel
	case job.ChannelID != nil:
		ch, err := r.loadChannelByID(*job.ChannelID)
		if err != nil {
			return nil
		}
		candidate = ch
	default:
		return nil
	}
	if !candidate.Enabled || !candidate.CanPost || !candidate.Integration.Enabled {
		return nil
	}
	return candidate
}

// loadChannelByID is a small helper around the DB so the resolver can keep its
// error branches readable.
func (r *CronRunner) loadChannelByID(id uint) (*database.Channel, error) {
	var ch database.Channel
	if err := r.db.Preload("Integration").First(&ch, id).Error; err != nil {
		return nil, err
	}
	return &ch, nil
}

// cronAgentSkillName is the system-skill name used as the root prompt for
// scheduled cron runs. Centralised so the runner, AGENTS.md generator, and
// tests agree on a single literal.
const cronAgentSkillName = "cron-agent"

// cronChannelMaxMessageBytes caps the byte size of an outbound cron message
// before it reaches the provider. It is provider-neutral: each provider still
// enforces its own platform limit at send time (Slack byte budget, Telegram /
// Discord message splitting). 8000 bytes keeps a cron post readable and
// bounds Telegram/Discord to a handful of split messages.
const cronChannelMaxMessageBytes = 8000

// capCronMessageBytes truncates the supplied message to fit
// cronChannelMaxMessageBytes, appending a clipped-marker so the operator can
// tell the body was cut. Avoids slicing in the middle of a multi-byte rune.
func capCronMessageBytes(msg string) string {
	if len(msg) <= cronChannelMaxMessageBytes {
		return msg
	}
	const suffix = "\n\n_...truncated. See full response in the UI._"
	cutoff := cronChannelMaxMessageBytes - len(suffix)
	if cutoff < 100 {
		cutoff = 100
	}
	// Walk cutoff back while the first EXCLUDED byte (msg[cutoff]) is a UTF-8
	// continuation byte (high bits 10xxxxxx). After the loop msg[cutoff] is a
	// rune start byte (or end-of-string), so msg[:cutoff] is valid UTF-8 and
	// never ends inside a multi-byte rune.
	for cutoff > 0 && cutoff < len(msg) && (msg[cutoff]&0xC0) == 0x80 {
		cutoff--
	}
	truncated := msg[:cutoff]
	if idx := strings.LastIndex(truncated, "\n"); idx > cutoff/2 {
		truncated = truncated[:idx]
	}
	return truncated + suffix
}

// recordResult persists the outcome of a tick. Uses Updates with a map so
// LastRunError can be cleared (assigned to "") when a tick succeeds.
// NextRunAt is recomputed when possible so the API does not show a stale
// firing time after a manual RunNow.
func (r *CronRunner) recordResult(job *database.CronJob, status string, errMsg string) {
	now := time.Now()
	updates := map[string]interface{}{
		"last_run_at":     now,
		"last_run_status": status,
		"last_run_error":  errMsg,
	}
	if schedule, err := r.parser.Parse(job.Schedule); err == nil {
		updates["next_run_at"] = schedule.Next(now)
	}
	if err := r.db.Model(&database.CronJob{}).Where("id = ?", job.ID).Updates(updates).Error; err != nil {
		slog.Warn("failed to persist cron tick result", "id", job.ID, "err", err)
		return
	}
	if status == database.CronJobRunStatusError {
		slog.Warn("cron tick failed", "uuid", job.UUID, "name", job.Name, "err", errMsg)
	} else {
		slog.Info("cron tick completed", "uuid", job.UUID, "name", job.Name)
	}
}

// ========== CRUD ==========

// preloadLLMSummary preloads the job's LLM config for display only, so the API
// key stays out of the row. resolveLLM reads the full config at tick time.
func preloadLLMSummary(db *gorm.DB) *gorm.DB {
	return db.Select("id", "name", "provider", "model")
}

// ListJobs returns every CronJob ordered by name. Preloads Channel + its
// Integration and the LLM config so the API response can render them without
// an N+1 query.
func (r *CronRunner) ListJobs() ([]database.CronJob, error) {
	var jobs []database.CronJob
	if err := r.db.Preload("Channel.Integration").Preload("LLMSettings", preloadLLMSummary).Order("name asc").Find(&jobs).Error; err != nil {
		return nil, fmt.Errorf("list cron jobs: %w", err)
	}
	return jobs, nil
}

// GetJobByUUID resolves a CronJob by its public UUID handle. Returns
// ErrCronJobNotFound when missing so handlers can return 404. Preloads the
// per-cron tool allowlist so callers (handler, runner) can inspect tools
// without an extra round trip.
func (r *CronRunner) GetJobByUUID(uuidStr string) (*database.CronJob, error) {
	var job database.CronJob
	err := r.db.Preload("Channel.Integration").Preload("LLMSettings", preloadLLMSummary).
		Where("uuid = ?", uuidStr).First(&job).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrCronJobNotFound
		}
		return nil, fmt.Errorf("get cron job %s: %w", uuidStr, err)
	}
	return &job, nil
}

// CreateJob inserts a new CronJob row, registers it with the scheduler, and
// returns the persisted row. Empty channelUUID is accepted; the runner falls
// back to the workspace default at tick time. tools is the cron's tool
// access (see CronJobTools). A nil llmConfigID means the active LLM config at
// tick time. Operator-created
// jobs are always IsSystem=false; system rows are seeded exclusively via
// database.SeedSystemCronJobs.
func (r *CronRunner) CreateJob(name, schedule, prompt string, channelUUID string, enabled, postResults bool, tools CronJobTools, llmConfigID *uint) (*database.CronJob, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("cron job name cannot be empty")
	}
	schedule = strings.TrimSpace(schedule)
	if err := r.validateSchedule(schedule); err != nil {
		return nil, err
	}
	if strings.TrimSpace(prompt) == "" {
		return nil, fmt.Errorf("cron job prompt cannot be empty")
	}

	var channelID *uint
	if channelUUID != "" {
		ch, err := r.channels.GetChannelByUUID(channelUUID)
		if err != nil {
			return nil, err
		}
		if !ch.CanPost {
			return nil, ErrChannelNotPostable
		}
		id := ch.ID
		channelID = &id
	}

	builtinNames := tools.BuiltinTools
	if builtinNames == nil {
		builtinNames = DefaultCronBuiltinTools
	}
	builtins, err := normalizeCronBuiltinTools(builtinNames)
	if err != nil {
		return nil, err
	}

	row := &database.CronJob{
		UUID:          uuid.New().String(),
		Name:          name,
		Schedule:      schedule,
		Prompt:        prompt,
		ChannelID:     channelID,
		Enabled:       enabled,
		PostResults:   postResults,
		ToolsEnabled:  tools.ToolsEnabled,
		BuiltinTools:  builtins,
		LLMSettingsID: llmConfigID,
	}
	if err := r.db.Transaction(func(tx *gorm.DB) error {
		if llmConfigID != nil {
			if err := lockLLMConfig(tx, *llmConfigID); err != nil {
				return err
			}
		}
		if err := tx.Create(row).Error; err != nil {
			return fmt.Errorf("create cron job: %w", err)
		}
		// GORM v2 omits zero-value bools from INSERT, so the column-level
		// `default:true` flips a caller-requested Enabled=false back to true.
		// Without this guard a "create-disabled" cron job would start firing
		// immediately — a particularly bad surprise for the create-then-review
		// workflow.
		if !enabled {
			if err := tx.Model(row).Update("enabled", false).Error; err != nil {
				return fmt.Errorf("apply enabled=false on create: %w", err)
			}
		}
		// Same zero-bool INSERT caveat as Enabled above: pin an explicit
		// PostResults=false so the column default doesn't flip it to true.
		if !postResults {
			if err := tx.Model(row).Update("post_results", false).Error; err != nil {
				return fmt.Errorf("apply post_results=false on create: %w", err)
			}
		}
		// Same zero-bool INSERT caveat: the column default is true.
		if !tools.ToolsEnabled {
			if err := tx.Model(row).Update("tools_enabled", false).Error; err != nil {
				return fmt.Errorf("apply tools_enabled=false on create: %w", err)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if err := r.Reload(row.ID); err != nil {
		slog.Warn("failed to schedule newly created cron job", "uuid", row.UUID, "err", err)
	}
	return r.GetJobByUUID(row.UUID)
}

// UpdateJob applies the supplied patch. Re-registers the scheduler entry so a
// schedule change, channel change, or enable/disable takes effect on the next
// firing without an API restart. System rows can be patched (operators must
// be able to enable/disable seeded crons + repoint their channel) but the
// row itself remains undeletable; DeleteJob enforces that.
func (r *CronRunner) UpdateJob(uuidStr string, patch CronJobUpdate) (*database.CronJob, error) {
	job, err := r.GetJobByUUID(uuidStr)
	if err != nil {
		return nil, err
	}

	updates := map[string]interface{}{}
	if patch.Name != nil {
		trimmed := strings.TrimSpace(*patch.Name)
		if trimmed == "" {
			return nil, fmt.Errorf("cron job name cannot be empty")
		}
		updates["name"] = trimmed
	}
	if patch.Schedule != nil {
		schedule := strings.TrimSpace(*patch.Schedule)
		if err := r.validateSchedule(schedule); err != nil {
			return nil, err
		}
		updates["schedule"] = schedule
	}
	if patch.Prompt != nil {
		if strings.TrimSpace(*patch.Prompt) == "" {
			return nil, fmt.Errorf("cron job prompt cannot be empty")
		}
		updates["prompt"] = *patch.Prompt
	}
	if patch.ChannelUUID != nil {
		if *patch.ChannelUUID == "" {
			updates["channel_id"] = nil
		} else {
			ch, err := r.channels.GetChannelByUUID(*patch.ChannelUUID)
			if err != nil {
				return nil, err
			}
			if !ch.CanPost {
				return nil, ErrChannelNotPostable
			}
			updates["channel_id"] = ch.ID
		}
	}
	if patch.Enabled != nil {
		updates["enabled"] = *patch.Enabled
	}
	if patch.PostResults != nil {
		updates["post_results"] = *patch.PostResults
	}
	if patch.ToolsEnabled != nil {
		updates["tools_enabled"] = *patch.ToolsEnabled
	}
	if patch.BuiltinTools != nil {
		builtins, err := normalizeCronBuiltinTools(*patch.BuiltinTools)
		if err != nil {
			return nil, err
		}
		updates["builtin_tools"] = builtins
	}
	if patch.LLMConfigID.Set {
		if patch.LLMConfigID.Value == nil {
			updates["llm_settings_id"] = nil
		} else {
			updates["llm_settings_id"] = *patch.LLMConfigID.Value
		}
	}
	if len(updates) == 0 {
		return job, nil
	}
	if err := r.db.Transaction(func(tx *gorm.DB) error {
		if id := patch.LLMConfigID.Value; patch.LLMConfigID.Set && id != nil {
			if err := lockLLMConfig(tx, *id); err != nil {
				return err
			}
		}
		if err := tx.Model(&database.CronJob{}).Where("id = ?", job.ID).Updates(updates).Error; err != nil {
			return fmt.Errorf("update cron job: %w", err)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if err := r.Reload(job.ID); err != nil {
		slog.Warn("failed to reload cron job after update", "uuid", job.UUID, "err", err)
	}
	return r.GetJobByUUID(job.UUID)
}

// DeleteJob removes a CronJob row and unregisters its scheduler entry.
// System rows (IsSystem=true) return ErrSystemCronImmutable so dreaming-style
// maintenance crons cannot be removed by an operator click — they can be
// disabled via UpdateJob instead.
func (r *CronRunner) DeleteJob(uuidStr string) error {
	job, err := r.GetJobByUUID(uuidStr)
	if err != nil {
		return err
	}
	if job.IsSystem {
		return ErrSystemCronImmutable
	}
	if err := r.db.Delete(&database.CronJob{}, job.ID).Error; err != nil {
		return fmt.Errorf("delete cron job: %w", err)
	}
	if err := r.Reload(job.ID); err != nil {
		slog.Warn("failed to unregister cron job after delete", "uuid", job.UUID, "err", err)
	}
	return nil
}

// lockLLMConfig rejects a reference to an unknown LLM config and locks the row,
// so it cannot be deleted before tx writes the reference. A disabled or
// unconfigured one is accepted: the tick then uses the active config.
func lockLLMConfig(tx *gorm.DB, id uint) error {
	var cfg database.LLMSettings
	err := tx.Clauses(clause.Locking{Strength: "SHARE"}).Select("id").First(&cfg, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return fmt.Errorf("%w: %d", ErrLLMConfigNotFound, id)
	}
	if err != nil {
		return fmt.Errorf("load LLM settings: %w", err)
	}
	return nil
}

// validateSchedule parses spec against the runner's standard 5-field parser
// and returns ErrInvalidCronSchedule when the parser rejects it. Surfaces the
// parser's own message so operators see "Expected 5 fields, found 4" rather
// than a generic "invalid".
func (r *CronRunner) validateSchedule(spec string) error {
	if spec == "" {
		return fmt.Errorf("%w: schedule cannot be empty", ErrInvalidCronSchedule)
	}
	if _, err := r.parser.Parse(spec); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidCronSchedule, err)
	}
	return nil
}

// ensure CronRunner satisfies the CronJobManager interface so wiring
// mismatches surface at compile-time.
var _ CronJobManager = (*CronRunner)(nil)
