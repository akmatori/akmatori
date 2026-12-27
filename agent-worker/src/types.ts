/**
 * Shared types for the agent worker, mirroring the Go WebSocket message protocol.
 *
 * These types match the JSON wire format used by the Go API server
 * (internal/handlers/agent_ws.go AgentMessage struct). Field names use
 * snake_case to match Go JSON tags exactly.
 */

// ---------------------------------------------------------------------------
// Message types (matches Go AgentMessageType constants)
// ---------------------------------------------------------------------------

/** Messages from API to agent worker */
export type APIToWorkerMessageType =
  | "new_incident"
  | "continue_incident"
  | "cancel_incident"
  | "proxy_config_update"
  | "oneshot_llm_request"
  | "codex_auth_request"
  | "llm_test_request";

/** Messages from agent worker to API */
export type WorkerToAPIMessageType =
  | "agent_output"
  | "agent_completed"
  | "agent_error"
  | "heartbeat"
  | "status"
  | "oneshot_llm_response"
  | "codex_auth_response"
  | "llm_test_response";

export type MessageType = APIToWorkerMessageType | WorkerToAPIMessageType;

export type CodexAuthAction = "status" | "start" | "cancel" | "disconnect";

export interface CodexAuthStatus {
  connected: boolean;
  pending: boolean;
  user_code?: string;
  error?: string;
}

/** What the operator has to fix when a test of an LLM configuration fails. */
export type LLMTestReason =
  | "invalid_key"
  | "no_credit"
  | "unknown_model"
  | "access_denied"
  | "not_found"
  | "rate_limited"
  | "unreachable"
  | "timeout"
  | "provider_error";

/** Result of llm_test_request (matches Go LLMTestResult). Never has the API key. */
export interface LLMTestResult {
  ok: boolean;
  reason?: LLMTestReason;
  message: string;
}

// ---------------------------------------------------------------------------
// Proxy configuration (matches Go ProxyConfig struct)
// ---------------------------------------------------------------------------

export interface ProxyConfig {
  url: string;
  no_proxy: string;
  llm_enabled: boolean;
  slack_enabled: boolean;
  zabbix_enabled: boolean;
  victoria_metrics_enabled: boolean;
}

// ---------------------------------------------------------------------------
// LLM settings (new multi-provider, replaces OpenAI-only fields)
// ---------------------------------------------------------------------------

export type LLMProvider =
  | "openai"
  | "openai-codex"
  | "anthropic"
  | "google"
  | "openrouter"
  | "custom"
  | "nvidia"
  | "minimax"
  | "ant-ling";

export type ThinkingLevel =
  | "off"
  | "minimal"
  | "low"
  | "medium"
  | "high"
  | "xhigh"
  | "max";

export interface LLMSettings {
  provider: LLMProvider;
  api_key: string;
  model: string;
  thinking_level: ThinkingLevel;
  base_url?: string;
  /** Operator's config name (llm_settings.name), for log lines only. */
  name?: string;

  // Operator-configured sampling overrides. Absent means the API sent nothing
  // for that parameter, so the request must omit it and let the provider
  // decide — the historical behaviour for every field here.
  temperature?: number;
  top_p?: number;
  top_k?: number;
  max_tokens?: number;
}

/**
 * Fallback LLM config as sent on the wire (`fallback_llm`). Same fields as the
 * primary config's flat frame fields; sampling fields are present only when
 * the operator set them (on one-shot frames they are already merged with the
 * call site's own max_tokens/temperature).
 */
export interface WireLLMConfig {
  name?: string;
  provider: string;
  api_key: string;
  model: string;
  thinking_level?: string;
  base_url?: string;
  temperature?: number;
  top_p?: number;
  top_k?: number;
  max_tokens?: number;
}

// ---------------------------------------------------------------------------
// Tool allowlist (sent with new_incident to restrict tool access)
// ---------------------------------------------------------------------------

export interface ToolAllowlistEntry {
  instance_id: number;
  logical_name: string;
  tool_type: string;
}

// ---------------------------------------------------------------------------
// WebSocket message (matches Go AgentMessage struct JSON wire format)
// ---------------------------------------------------------------------------

/**
 * WebSocketMessage is the on-the-wire JSON envelope exchanged between the
 * Go API server and this worker over the WebSocket connection.
 *
 * Field names and omitempty semantics match the Go struct tags exactly so
 * both sides can deserialize each other's messages without changes.
 */
export interface WebSocketMessage {
  type: MessageType;
  codex_auth_action?: CodexAuthAction;
  codex_auth?: CodexAuthStatus;
  llm_test?: LLMTestResult;
  incident_id?: string;
  task?: string;
  message?: string;
  output?: string;
  session_id?: string;
  error?: string;
  data?: Record<string, unknown>;

  // Execution metrics (sent with agent_completed)
  tokens_used?: number;
  execution_time_ms?: number;

  // Granular usage (sent with agent_completed): provider-reported splits of
  // tokens_used, plus the run's dollar cost computed from the SDK's
  // per-model pricing at run time (0 when pricing is unknown, e.g. custom
  // providers). Persisted per run by the API for model performance stats.
  input_tokens?: number;
  output_tokens?: number;
  cache_read_tokens?: number;
  cache_write_tokens?: number;
  cost_usd?: number;

  // Name of the last skill whose SKILL.md the agent read (sent with
  // agent_completed; drives formatting-rule matching on the API side)
  last_skill?: string;

  // LLM settings (sent with new_incident)
  provider?: string;
  api_key?: string;
  model?: string;
  thinking_level?: string;
  base_url?: string;
  /** Name of the primary config (for log lines). */
  llm_name?: string;

  /**
   * Fallback config (new_incident, continue_incident, oneshot_llm_request).
   * Absent when the operator set none: behaviour is then unchanged.
   */
  fallback_llm?: WireLLMConfig;

  /**
   * Which config answered (agent_completed, agent_error,
   * oneshot_llm_response). llm_fallback_from/llm_fallback_reason are set only
   * when the fallback was used.
   */
  llm_provider?: string;
  llm_model?: string;
  llm_thinking_level?: string;
  llm_fallback_from?: string;
  llm_fallback_reason?: string;

  // Proxy configuration with toggles (sent with new_incident)
  proxy_config?: ProxyConfig;

  // Enabled skill names (sent with new_incident to filter skill discovery)
  enabled_skills?: string[];

  // Tool allowlist (sent with new_incident to restrict tool access)
  tool_allowlist?: ToolAllowlistEntry[];

  // One-shot LLM request/response correlation and payload
  request_id?: string;
  /** One-shot: how long the API waits (sent with a fallback only). LLM test: the provider's time limit. */
  timeout_ms?: number;
  system?: string;
  user?: string;
  summary?: string;

  // Sampling parameters. Sent with new_incident/continue_incident from the
  // active LLM config, and with oneshot_llm_request as the call-site value
  // (already overridden by the config on the Go side when one is set). The Go
  // struct uses pointers so an explicit 0 survives `omitempty` — treat a
  // missing field, and only a missing field, as "provider default".
  max_tokens?: number;
  temperature?: number;
  top_p?: number;
  top_k?: number;

  // Per-call run identifier. The API stamps a fresh run_id on every
  // new_incident / continue_incident; the worker must echo it back on every
  // agent_output / agent_completed / agent_error frame so the API can drop
  // late frames from a superseded run.
  run_id?: string;
}

// ---------------------------------------------------------------------------
// Execution result (matches Go agent-worker ExecuteResult)
// ---------------------------------------------------------------------------

export interface ExecuteResult {
  session_id: string;
  response: string;
  full_log: string;
  error?: string;
  tokens_used: number;
  execution_time_ms: number;
  /** Provider-reported token splits summed across turns + compactions. */
  input_tokens?: number;
  output_tokens?: number;
  cache_read_tokens?: number;
  cache_write_tokens?: number;
  /** Run cost in USD from the SDK's per-model pricing (0 when unknown). */
  cost_usd?: number;
  /** Path to JSONL session export file (for post-mortem analysis) */
  session_export?: string;
  /** Name of the last skill whose SKILL.md the agent read during the run */
  last_skill?: string;
  /**
   * Worker-internal: tool calls of this attempt that can change something
   * (not read/ls/grep/find/tool discovery). Never sent to the API.
   */
  tool_calls?: number;
  /** Which config answered; see WebSocketMessage.llm_*. */
  llm_provider?: string;
  llm_model?: string;
  llm_thinking_level?: string;
  llm_fallback_from?: string;
  llm_fallback_reason?: string;
}

// ---------------------------------------------------------------------------
// Helper: create a typed message with only the relevant fields populated
// ---------------------------------------------------------------------------

export function createMessage(
  type: MessageType,
  fields?: Omit<WebSocketMessage, "type">,
): WebSocketMessage {
  const msg: WebSocketMessage = { type };
  if (fields) {
    Object.assign(msg, fields);
  }
  return msg;
}

// ---------------------------------------------------------------------------
// Serialization helpers
// ---------------------------------------------------------------------------

/** Serialize a WebSocketMessage to JSON, omitting undefined and null values. */
export function serializeMessage(msg: WebSocketMessage): string {
  return JSON.stringify(msg, (_key, value) => {
    if (value === undefined || value === null) return undefined;
    return value;
  });
}

/** Deserialize a JSON string into a WebSocketMessage. */
export function deserializeMessage(json: string): WebSocketMessage {
  return JSON.parse(json) as WebSocketMessage;
}
