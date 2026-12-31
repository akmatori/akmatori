---
paths:
  - "**/internal/services/**"
  - "**/internal/alerts/extraction/**"
  - "**/agent-worker/src/oneshot-llm.ts"
---

# One-shot LLM path

Use the one-shot path for short non-agent calls such as: incident title generation,
free-form alert extraction, Slack final-message summarization, response formatting,
feedback classification, operator text → memory draft, alert correlation, event
classification (webhook items get their own call; free-text sources get the class fields
inside the extraction call).

- API frame type is `oneshot_llm_request`; worker replies with `oneshot_llm_response`
- Go callers depend on `services.OneShotLLMCaller`, not concrete worker code
- If the worker is disconnected, callers must fail gracefully and use deterministic fallbacks
- `oneshot-llm.ts` retries once without `temperature` when a provider rejects it, then caches
  that model key for the worker lifetime
- a broken connection (`terminated`, `ECONNRESET`, `fetch failed`, ...) is retried at most 2 times
  (0.5 s, 1 s delays), and only within 30 s of the first attempt, because the Go callers stop
  waiting after 50 s at most. The gcore DeepSeek gateway sometimes closes the stream: before this, about 1 call
  in 9 fell back (no merge pass, fallback extraction). Provider errors with an answer are not retried
- `maxTokens` from Go callers is the ANSWER budget. For a model with `reasoning: true` (all
  synthesized custom specs) the worker adds `REASONING_HEADROOM_TOKENS` (4096), because providers
  count reasoning against the same limit; an empty answer with `stopReason: "length"` throws, so the
  Go caller logs an error instead of reading "" as a real answer
- synthesized `custom` specs set `compat.supportsDeveloperRole: false`: pi-ai sends the system prompt as role `developer` for a reasoning model on an
  unknown URL, and gateways can drop that role silently — gcore's DeepSeek endpoint did, so every
  one-shot call ran with no instructions (prose instead of JSON, 30-40 s per call)
- time limits: Go callers own the deadline (correlation, merge, alert extraction and response
  formatting 45 s: a reasoning model needs 13-20 s for a 25-candidate prompt; memory extraction and
  context summaries 50 s, the longest); the worker limit (60 s) stays above them. It holds for each
  request and, in `runOneshotWithFallback`, for the whole call: a request timeout may not end a stream
  that stalls after the headers. A generated title on several lines or over 120 runes is rejected
  for the fallback
- fallback LLM (#105): the transport (`agent_ws.go` `fallbackWire`) adds `fallback_llm` to every
  `oneshot_llm_request` when an `llm_settings` row has `fallback=true`; its sampling is the call
  site's values with the FALLBACK's overrides on top. `runOneshotWithFallback` retries on it after a
  transient error (`isFallbackEligibleError` in `llm-fallback.ts`), so classification does not drop
  to `extraction_mode: fallback` only because the primary is down. Go callers need no change
- If a feature only needs a single completion, do not spin up a full agent session

Key files: `internal/services/title_generator.go`, `internal/services/slack_summarizer.go`,
`internal/services/feedback_classifier.go`, `agent-worker/src/oneshot-llm.ts`
