---
paths:
  - "**/internal/slack/**"
  - "**/internal/messaging/**"
  - "**/internal/handlers/slack_*.go"
  - "**/internal/handlers/alert_slack.go"
  - "**/internal/handlers/api_channels.go"
  - "**/internal/handlers/api_integrations.go"
  - "**/internal/services/channel_service.go"
  - "**/internal/services/slack_summarizer.go"
---

# Channels, Integrations, and outbound routing

Operators configure a messaging `Integration` (provider credentials) and `Channel` rows under it.
Triggers (alert sources, cron jobs, workspace default) reference Channels by UUID. Slack is
inbound + outbound; Telegram, Discord and Zulip are outbound-only providers (`can_listen=true`
is rejected by the channels API).

- never call Slack APIs directly from handlers or services — resolve a `Channel` and go through
  `ProviderRegistry.Get(channel.Integration.Provider)` (`PostMessage` / `PostThreadReply` /
  `UpdateMessage`). Never legacy `SlackSettings.AlertsChannel`. New providers register in
  `internal/messaging/` and are picked up by provider name.
- alert routing: `ChannelService.ResolveForAlertSource(asi)` — explicit `notification_channel_id`
  wins, else the provider's `is_default_post=true` Channel
- at most one `is_default_post=true` per provider (partial-unique index + service-layer check)
- inbound listening reads `Channel.ExtractionPrompt` + the `ProcessBotMessages`/`ProcessHumanMessages`
  source gates (`slack.go` dispatch); `process_bot_messages` backfills true on upgrade
  (preMigrate in db.go). `on_change` (`store` default | `run`), `on_change_filter`, `on_change_skill`
  decide whether a `change` message starts a thread-reply run (see the `events` rule); the service
  rejects `run` without `can_listen` + `can_post` and an invalid filter regex
- `Channel.CanPost`/`CanListen` gate which triggers may reference a channel; `can_listen=true,
  can_post=false` = silent listener: alerts investigated, results UI-only, no replies/reactions/banner
  (listener flow + `incidentThreadPostable`)
- the `slack_channel` AlertSourceInstance type is deprecated and UI-hidden; do not reintroduce it
- outbound text handed to a `Provider` is provider-neutral GitHub-flavored Markdown; each provider
  renders it and enforces its own limit at send time (Slack: `MarkdownToSlack` + 8000-byte cap;
  Telegram: HTML `parse_mode`, 4096-char split, plain-text retry on "can't parse entities";
  Discord: Markdown, 2000-char split, code fences closed/reopened; Zulip: Markdown, mentions made
  silent (`@**x**` → `@_**x**`), 10000-char split, code fences closed/reopened). Never pre-render mrkdwn
  before a `Provider` call or before storing a response; Slack-only direct-client paths
  (`finalizeSlackMessageBody`, mention replies) convert at that boundary
- Telegram/Discord read `bot_token` from the channel's Integration at call time (loaded when not
  preloaded); Telegram external_id = chat id, optional `chat:topic` suffix; Discord = channel id
- Zulip (outbound only): credentials `site_url`, `email`, `api_key` (bot, HTTP basic auth;
  required on create) and optional `topic` (default "Akmatori", cut to 60 chars); external_id =
  channel (stream) name or id. API calls are form-encoded through `botHTTP` (timeout, proxy, one
  429 retry). A thread reply posts to the parent's stream + topic (`GET /messages/{id}` →
  `message.display_recipient` / `message.subject`), falling back to the channel's topic
- providers that implement `messaging.CredentialTester` back `POST /api/integrations/{uuid}/test`

## Slack investigation UX

- long investigations use the Slack typing/banner flow, no placeholder reply
- typing state = `assistant.threads.setStatus` plus the hourglass reaction
- progress banner content comes from the latest reasoning line via `SlackProgressStreamer`
- final thread output is summarized to fit Slack byte limits; any new Slack-facing summary or
  banner text must truncate safely and degrade cleanly
- mention handling is classify-first: confident operator feedback is stored as memory; other
  mentions continue the investigation. A `remember: X` / `/remember X` / `!remember X` reply is
  stored as memory before any classification, on both the mention and the non-mention path
  (`rememberCommand`, `captureRemember`); it needs no LLM
- feedback ack: non-mention confident feedback → stored silently; @mention confident feedback →
  short text via injectable `feedbackAcker`, best-effort; never a reaction
- session resume is NOT used — Slack chat starts a fresh agent session per turn

Key files: `internal/handlers/slack_processor.go` (message/mention handling, reads
`Channel.ExtractionPrompt`), `internal/handlers/slack_progress.go` (reasoning-line streaming),
`internal/handlers/alert_slack.go` (outbound routing), `internal/services/channel_service.go`
(`ResolveDefault`, `ResolveForAlertSource`), `internal/services/slack_summarizer.go`,
`internal/messaging/` (`Provider`, `ProviderRegistry`, slack / telegram / discord providers,
`render_telegram.go`, `render_discord.go`)
