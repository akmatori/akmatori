/**
 * Agent runner wrapping the pi-mono SDK.
 *
 * Creates and manages pi-mono agent sessions for incident analysis and
 * remediation. Handles multi-provider authentication, event streaming,
 * session lifecycle (execute / resume / cancel), and proxy configuration.
 */

import { AKMATORI_SYSTEM_PROMPT } from "./system-prompt.js";
import * as fs from "node:fs";
import * as path from "node:path";
import {
  createAgentSession,
  AgentSession,
  ModelRuntime,
  SessionManager,
  SettingsManager,
  DefaultResourceLoader,
  createBashToolDefinition,
  createCodemodeExtension,
  getAgentDir,
  type AgentSessionEvent,
} from "@earendil-works/pi-coding-agent";
import { getBuiltinModel, getBuiltinModels } from "@earendil-works/pi-ai/providers/all";
import type { AssistantMessage, Model, ThinkingLevel as PiThinkingLevel } from "@earendil-works/pi-ai";
import type { LLMSettings, ExecuteResult, ProxyConfig, ThinkingLevel, ToolAllowlistEntry } from "./types.js";
import { applyProxyConfig } from "./proxy.js";
import { PROVIDER_TIMEOUT_MS } from "./provider-timeout.js";
import { CODEX_PROVIDER, createCodexRuntime, isCodexAuthError, resolveCodexAccessToken } from "./codex-auth.js";
import { createSamplingPayloadHook, pickSamplingParams } from "./sampling.js";
import {
  describeLLM,
  emptyStopFailure,
  isFallbackEligibleError,
  llmKey,
  noReplayNotice,
  primaryBreaker,
  shortError,
  skipNotice,
  switchNotice,
  usedInfo,
  type LLMUsedInfo,
} from "./llm-fallback.js";

/** Flags a fallback-enabled run as cancelled or replaced. */
interface RunToken {
  cancelled: boolean;
  /** A newer run was launched for the scope; it owns the shared workDir files. */
  replaced: boolean;
}

/** Lets the primary attempt's session continue on the fallback LLM. */
interface SessionFallback {
  settings: LLMSettings;
  /** Called when the primary's error is final, before the switch. */
  onPrimaryFailure: () => void;
  /** True once a newer run was launched for the same scope. */
  isReplaced: () => boolean;
}

/** One attempt of a run. Only the primary attempt gets a sessionFallback. */
type RunAttempt<P> = (
  p: P,
  ownerCheck?: () => boolean,
  sessionFallback?: SessionFallback,
) => Promise<ExecuteResult>;

/**
 * Sent to the fallback model when it takes over a session. pi leaves the
 * failed assistant message out of the request; finished tool calls and their
 * results stay in it.
 */
const CONTINUE_PROMPT =
  "The previous model call failed. Continue the task from where it stopped. " +
  "The tool calls that already finished are in this conversation with their results; do not repeat them.";

/**
 * Tools that only read: running them again on the fallback model cannot
 * repeat a change. Everything else (bash, gateway_call, execute_script,
 * write/edit, codemode) counts as a possible side effect.
 */
const READ_ONLY_TOOLS = new Set([
  "read",
  "ls",
  "grep",
  "find",
  "list_tool_types",
  "list_tools_for_tool_type",
  "get_tool_detail",
]);

/** Stamp which LLM config answered onto a run result. */
function withUsed(result: ExecuteResult, used: LLMUsedInfo): ExecuteResult {
  return { ...result, ...used };
}
import {
  formatToolArgs,
  formatToolOutput,
  extractToolText,
  type ToolExecutionTrace,
} from "./tool-output-formatter.js";
import { GatewayClient } from "./gateway-client.js";
import { createToolOutputLimitExtension } from "./tool-output-limit.js";
import { createToolNotFoundHintExtension } from "./tool-not-found-hint.js";
import { createGatewayCallTool, createGatewayFetchTool, createListToolsForToolTypeTool, createGetToolDetailTool, createListToolTypesTool, createExecuteScriptTool } from "./gateway-tools.js";
import { RETIRED_CATALOG_MODELS } from "./retired-models.js";

// ---------------------------------------------------------------------------
// Tool calling guidelines attached to the bash tool definition via typed
// promptGuidelines (ToolDefinition.promptGuidelines: string[]).
// ---------------------------------------------------------------------------

/**
 * Guidelines for infrastructure tool usage, attached to the bash tool
 * ToolDefinition via the typed `promptGuidelines` property (pi-mono 0.59.0+).
 * These appear in the system prompt's Guidelines section automatically when
 * the bash tool is active.
 *
 * Prior to 0.62.0, we used `(bashTool as any).promptGuidelines` on an
 * AgentTool instance. Since 0.62.0, built-in tools carry proper
 * ToolDefinition metadata, so we use `createBashToolDefinition()` which
 * returns a typed ToolDefinition with a `promptGuidelines: string[]` property.
 */
const BASH_TOOL_GUIDELINES: string[] = [
  "ALL infrastructure operations go through gateway_call. NEVER call tool names directly (e.g. victoria_metrics.label_values, ssh.execute_command, zabbix.get_hosts). Infrastructure tools: gateway_call, list_tools_for_tool_type, get_tool_detail, list_tool_types, execute_script.",
  "If you get a \"Tool not found\" error, you are calling it wrong — use gateway_call instead. Example: gateway_call(\"victoria_metrics.instant_query\", {query: \"up\"}, \"my-vm-instance\").",
  "ALWAYS use the read tool to load the relevant SKILL.md file first — it contains your instructions and output format requirements. Then read connected-tools/SKILL.md before the first gateway_call: it lists every connected tool with parameter schemas and gateway_call examples.",
  "Only use list_tools_for_tool_type for a tool that connected-tools/SKILL.md does not list. Use get_tool_detail to read the parameter descriptions of a listed function before its first call or after a refused call.",
  "For batch operations across multiple hosts or complex data processing, use execute_script. It runs JavaScript with built-in gateway_call(), list_tools_for_tool_type(), get_tool_detail(), and synchronous fs (readFileSync, writeFileSync). Do NOT use require() or import() in scripts.",
];

// ---------------------------------------------------------------------------
// Provider retry defaults (pi-mono 0.70.1+ retry.provider.* settings)
// ---------------------------------------------------------------------------

/**
 * Default provider-level retry/timeout settings forwarded to pi-mono via
 * SettingsManager. The 10-minute timeout protects long alert investigations
 * against slow on-prem/OpenRouter models that would otherwise abort mid-stream.
 */
const DEFAULT_PROVIDER_RETRY = {
  timeoutMs: PROVIDER_TIMEOUT_MS,
  maxRetries: 3,
  maxRetryDelayMs: 60_000,
} as const;

// ---------------------------------------------------------------------------
// Types
// ---------------------------------------------------------------------------

export interface ExecuteParams {
  incidentId: string;
  /** Agent run id from the WebSocket frame; sent to the gateway as X-Run-ID. */
  runId?: string;
  task: string;
  llmSettings: LLMSettings;
  /** Used when the primary fails with a transient provider error. */
  fallbackLlmSettings?: LLMSettings;
  proxyConfig?: ProxyConfig;
  workDir: string;
  /** Names of enabled skills — only these will be loaded from the shared skills directory */
  enabledSkills?: string[];
  /** Tool instances the incident is authorized to use. When undefined, the gateway allows all tools (safe default for direct/debug calls). */
  toolAllowlist?: ToolAllowlistEntry[];
  onOutput: (text: string) => void;
  onEvent?: (event: AgentSessionEvent) => void;
  /**
   * Called once the session has been added to activeSessions. The orchestrator
   * uses this to release a per-incident launch chain so the next launch's
   * abortInFlightSession sees the registered session instead of an empty slot
   * during the bootstrap window.
   */
  onRegistered?: () => void;
}

export interface ResumeParams {
  incidentId: string;
  /** See ExecuteParams.runId. */
  runId?: string;
  sessionId: string;
  message: string;
  llmSettings: LLMSettings;
  /** See ExecuteParams.fallbackLlmSettings. */
  fallbackLlmSettings?: LLMSettings;
  proxyConfig?: ProxyConfig;
  workDir: string;
  /** Names of enabled skills — only these will be loaded from the shared skills directory */
  enabledSkills?: string[];
  /** Tool instances the incident is authorized to use. When undefined, the gateway allows all tools (safe default for direct/debug calls). */
  toolAllowlist?: ToolAllowlistEntry[];
  onOutput: (text: string) => void;
  onEvent?: (event: AgentSessionEvent) => void;
  /** See ExecuteParams.onRegistered. */
  onRegistered?: () => void;
}

export interface AgentRunnerConfig {
  mcpGatewayUrl: string;
  /** Directory containing SKILL.md definitions for pi-mono resource loader */
  skillsDir?: string;
  /**
   * Spike flag (AKMATORI_CODEMODE=1): enable pi's built-in `codemode` tool
   * next to `execute_script`. Scripts run in pi's QuickJS sandbox and reach
   * the gateway through the codemode-only `gateway_fetch` tool, which returns
   * complete results instead of the 32 KB preview. Off by default until the
   * bench compares the two.
   */
  codemode?: boolean;
}

// ---------------------------------------------------------------------------
// Thinking level mapping
// ---------------------------------------------------------------------------

/**
 * Map our ThinkingLevel to pi-mono's. pi-mono accepts "off" at the
 * createAgentSession boundary (pi-agent-core ThinkingLevel includes it), even
 * though pi-ai's narrower ThinkingLevel does not. For OpenAI-compatible
 * providers without a thinkingLevelMap, pi-mono omits `reasoning_effort`
 * entirely when level is "off" — which matches what users mean by "off" and
 * avoids OpenAI-compatible gateways that reject "minimal" (some only accept
 * high|medium|low|none).
 */
/**
 * Extract the skill name from a read-tool path when it targets a SKILL.md
 * inside the shared skills directory (<skillsDir>/<name>/SKILL.md). Returns
 * undefined for any other path, a missing skillsDir, or non-string input.
 * Used to track the last skill the agent consulted during a run, which the
 * API matches against formatting rules.
 */
export function extractSkillNameFromReadPath(
  skillsDir: string | undefined,
  rawPath: unknown,
): string | undefined {
  if (!skillsDir || typeof rawPath !== "string" || rawPath.length === 0) {
    return undefined;
  }
  const base = path.resolve(skillsDir);
  const resolved = path.resolve(rawPath);
  if (!resolved.startsWith(base + path.sep)) {
    return undefined;
  }
  const rel = resolved.slice(base.length + 1).split(path.sep);
  if (rel.length !== 2 || rel[1] !== "SKILL.md" || rel[0] === "") {
    return undefined;
  }
  // Generated system skills (the tool list) are read by every run; they
  // must not replace the domain skill that formatting rules match on.
  if (GENERATED_SKILL_NAMES.has(rel[0])) {
    return undefined;
  }
  return rel[0];
}

/** Generated system skills that never latch last_skill. */
export const GENERATED_SKILL_NAMES: ReadonlySet<string> = new Set(["connected-tools"]);

export function mapThinkingLevel(level: ThinkingLevel): PiThinkingLevel | "off" {
  if (level === "off") return "off";
  const valid: PiThinkingLevel[] = ["minimal", "low", "medium", "high", "xhigh", "max"];
  return valid.includes(level as PiThinkingLevel) ? (level as PiThinkingLevel) : "medium";
}

// ---------------------------------------------------------------------------
// Usage accumulation
// ---------------------------------------------------------------------------

/**
 * The slice of pi-ai's Usage object the worker reads. `cost` is computed by
 * the SDK from the model's per-token pricing at request time — an all-zeros
 * cost table (synthesized custom models) yields cost.total 0.
 */
export interface RunUsage {
  input?: number;
  output?: number;
  cacheRead?: number;
  cacheWrite?: number;
  totalTokens?: number;
  cost?: { total?: number };
}

/** Per-run usage totals summed across turn_end and compaction_end events. */
export interface UsageTotals {
  totalTokens: number;
  input: number;
  output: number;
  cacheRead: number;
  cacheWrite: number;
  costUsd: number;
}

/**
 * Text of the LAST assistant message (an aborted message with no content is
 * skipped), or undefined when it has no text. This is the pi 1.4.0 rule of
 * `getLastAssistantText()`. pi 1.6.0 changed that method to walk back past a
 * failed, aborted or tool-only reply to an earlier message with text, so a
 * run that ended in an error would report interim text ("Let me check…") or,
 * on a continued session, an answer to an earlier prompt as its result.
 */
export function finalAssistantText(
  messages: ReadonlyArray<{ role: string; stopReason?: string; content?: unknown }>,
): string | undefined {
  for (let i = messages.length - 1; i >= 0; i--) {
    const msg = messages[i];
    if (msg.role !== "assistant") continue;
    const content = Array.isArray(msg.content) ? msg.content : [];
    if (msg.stopReason === "aborted" && content.length === 0) continue;
    const text = content
      .filter((c): c is { type: "text"; text: string } => c?.type === "text" && typeof c.text === "string")
      .map((c) => c.text)
      .join("");
    return text.trim() || undefined;
  }
  return undefined;
}

/**
 * `text` without the `<think>` blocks at its start. Some servers send a
 * model's thoughts as text. A block that is never closed runs to the end.
 */
export function stripLeadingThoughts(text: string): string {
  let rest = text;
  while (rest.trimStart().startsWith("<think>")) {
    const end = rest.indexOf("</think>");
    if (end === -1) return "";
    rest = rest.slice(end + "</think>".length).trimStart();
  }
  return rest;
}

/** Error of a run whose result holds thoughts and no report. */
export const NO_REPORT_ERROR =
  "No report: nothing is left to show as the result after removing the model's <think> text.";

export function addUsage(totals: UsageTotals, usage: RunUsage): void {
  totals.totalTokens += usage.totalTokens ?? 0;
  totals.input += usage.input ?? 0;
  totals.output += usage.output ?? 0;
  totals.cacheRead += usage.cacheRead ?? 0;
  totals.cacheWrite += usage.cacheWrite ?? 0;
  totals.costUsd += usage.cost?.total ?? 0;
}

/** Map accumulated totals onto ExecuteResult's wire-named usage fields. */
export function usageResultFields(totals: UsageTotals): {
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  cost_usd: number;
} {
  return {
    input_tokens: totals.input,
    output_tokens: totals.output,
    cache_read_tokens: totals.cacheRead,
    cache_write_tokens: totals.cacheWrite,
    cost_usd: totals.costUsd,
  };
}

// ---------------------------------------------------------------------------
// Model resolution
// ---------------------------------------------------------------------------

/**
 * Resolve a Model object from provider + model ID using pi-ai's registry.
 * Falls back to creating a custom model spec if the model isn't in the
 * built-in registry (e.g. custom endpoints or new models).
 */
/** Provider → pi API used when a model is not in the built-in registry. */
const PROVIDER_API_MAP: Record<string, string> = {
  openai: "openai-responses",
  anthropic: "anthropic-messages",
  google: "google-generative-ai",
  openrouter: "openai-completions",
  custom: "openai-completions",
  nvidia: "openai-completions",
  minimax: "anthropic-messages",
  "ant-ling": "openai-completions",
};

/**
 * OpenRouter app attribution (openrouter.ai/docs/app-attribution): requests
 * that carry these headers count toward Akmatori on OpenRouter's app pages and
 * rankings. pi attributes agent-loop requests to pi.dev (only while pi install
 * telemetry is on) and one-shot requests to nobody. The header names match
 * pi-ai's own spelling exactly: openai-completions merges
 * `{ ...identityHeaders, ...model.headers }` case-sensitively, so model
 * headers replace pi's values instead of sending a second copy.
 * Operators turn it off with AKMATORI_OPENROUTER_ATTRIBUTION=0.
 */
export const OPENROUTER_ATTRIBUTION_HEADERS: Readonly<Record<string, string>> = {
  "HTTP-Referer": "https://akmatori.com",
  "X-OpenRouter-Title": "Akmatori",
  "X-OpenRouter-Categories": "cloud-agent",
};

export function openRouterAttributionEnabled(
  value: string | undefined = process.env.AKMATORI_OPENROUTER_ATTRIBUTION,
): boolean {
  if (value === undefined) return true;
  return !["0", "false", "no", "off"].includes(value.trim().toLowerCase());
}

function isOpenRouterTarget(provider: string, baseUrl: string | undefined): boolean {
  return provider === "openrouter" || (baseUrl ?? "").includes("openrouter.ai");
}

export function resolveModel(
  provider: string,
  modelId: string,
  baseUrl?: string,
): Model<any> {
  const model = resolveModelSpec(provider, modelId, baseUrl);
  if (!openRouterAttributionEnabled() || !isOpenRouterTarget(provider, model.baseUrl)) {
    return model;
  }
  // Operator-set model headers (none today) win over the defaults.
  return { ...model, headers: { ...OPENROUTER_ATTRIBUTION_HEADERS, ...model.headers } };
}

/**
 * A model is not in the catalog, its provider has no catalog URL for the
 * model's API, and the operator set no base URL. A configuration error: never
 * fallback-eligible, whatever the model id spells.
 */
export class MissingBaseUrlError extends Error {
  constructor(provider: string, modelId: string) {
    super(
      `No base URL for ${provider}/${modelId}: the model is not in the built-in catalog and no base URL is set. Set the provider's base URL in LLM settings.`,
    );
    this.name = "MissingBaseUrlError";
  }
}

export function isMissingBaseUrlError(err: unknown): err is MissingBaseUrlError {
  return err instanceof MissingBaseUrlError;
}

/**
 * The provider whose endpoint the SDK behind each API uses when the base URL
 * is empty. For that provider an empty URL is right: the SDK default and the
 * SDK's own env overrides (e.g. GOOGLE_GEMINI_BASE_URL) keep working.
 */
const API_SDK_DEFAULT_PROVIDER: Record<string, string> = {
  "openai-completions": "openai",
  "openai-responses": "openai",
  "anthropic-messages": "anthropic",
  "google-generative-ai": "google",
};

/**
 * Base URL for a synthesized spec (a model id that is not in pi's catalog)
 * when the operator set none. Any other provider must not get an empty URL:
 * the OpenAI client turns "" into https://api.openai.com/v1 (and the
 * Anthropic client into api.anthropic.com), so an ant-ling, nvidia,
 * openrouter or minimax key and the prompt would go to another vendor. Use
 * the URL of the provider's catalog models with the same API; none (custom
 * provider) → fail before any request is sent.
 */
function synthesizedBaseUrl(provider: string, apiType: string, modelId: string): string {
  if (API_SDK_DEFAULT_PROVIDER[apiType] === provider) return "";
  let models: Model<any>[] = [];
  try {
    models = getBuiltinModels(provider as any) ?? [];
  } catch {
    // Unknown provider id: no catalog.
  }
  const match = models.find((m) => m.api === apiType && m.baseUrl);
  if (match) return match.baseUrl;
  throw new MissingBaseUrlError(provider, modelId);
}

function resolveModelSpec(
  provider: string,
  modelId: string,
  baseUrl?: string,
): Model<any> {
  if (provider === CODEX_PROVIDER) {
    const model = getBuiltinModels(CODEX_PROVIDER).find((entry) => entry.id === modelId);
    if (!model) {
      throw new Error(`Unknown Codex subscription model "${modelId}". Choose a model from the Codex catalog.`);
    }
    // Subscription requests count toward the ChatGPT plan's Codex usage.
    return { ...model, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 } };
  }
  try {
    const builtInModel = getBuiltinModel(provider as any, modelId as any);
    // pi-ai may return undefined for unknown/custom models instead of throwing.
    // In that case, we must fall back to a custom model spec.
    if (builtInModel) {
      // Some anthropic-messages built-ins (e.g. MiniMax-M3) lack
      // forceAdaptiveThinking in the SDK registry. For providers in
      // ADAPTIVE_THINKING_REQUIRED_PROVIDERS, merge the flag so they use
      // effort-based adaptive thinking instead of the older budget-based
      // interleaved-thinking path, which MiniMax's endpoint does not support.
      // Native Anthropic models must NOT receive the flag: the SDK intentionally
      // leaves it off for models that use budget-based thinking (e.g.
      // claude-sonnet-4-5, claude-haiku-4-5).
      //
      // The compat check uses (model as any) because TypeScript 5.9's
      // Set.has() narrowing interacts with Model<any>'s generic conditional
      // compat type, causing the narrowed compat to evaluate incorrectly
      // when builtInModel.api === "anthropic-messages" is inside a complex
      // && chain. The cast is safe: we only read forceAdaptiveThinking,
      // which is defined on AnthropicMessagesCompat when api is anthropic-messages.
      let resolved: typeof builtInModel = builtInModel;
      if (
        ADAPTIVE_THINKING_REQUIRED_PROVIDERS.has(provider) &&
        builtInModel.api === "anthropic-messages" &&
        !(builtInModel as any).compat?.forceAdaptiveThinking
      ) {
        const existingCompat = (builtInModel as any).compat ?? {};
        resolved = { ...builtInModel, compat: { ...existingCompat, forceAdaptiveThinking: true } } as typeof builtInModel;
      }
      // When the operator configured a custom base URL, apply it even for
      // built-in models so on-prem/private endpoints are used instead of the
      // SDK's public default.
      return baseUrl ? { ...resolved, baseUrl } : resolved;
    }
  } catch {
    // Continue to fallback model spec below.
  }

  // Model not in built-in registry - create a custom model spec.
  // This handles custom providers, openrouter, and newly released models.
  const apiType = PROVIDER_API_MAP[provider] ?? "openai-completions";

  // Build compat flags for the synthesized model spec:
  // - Disable OpenAI-specific cache fields for custom (OpenAI-compatible) endpoints;
  //   many gateways reject prompt_cache_key / prompt_cache_retention with 400.
  // - Enable adaptive thinking format for any provider using the Anthropic Messages API
  //   (e.g. minimax, on-prem Anthropic-compatible endpoints). The flag tells pi-ai to
  //   use the adaptive thinking wire format even when the model is not in the built-in
  //   registry.
  // - Mirror ant-ling's built-in compat for unknown models (pi 1.7.0: the
  //   DeepSeek-style `thinking` wire format; "ant-ling" is now only a
  //   deprecated alias of it). The endpoint rejects OpenAI-specific fields
  //   like store, developer role, and prompt_cache_retention.
  // - Send instructions as role "system" on custom endpoints. pi-ai sends
  //   "developer" for a reasoning model on any URL it does not recognize, and
  //   OpenAI-compatible gateways (vLLM/SGLang chat templates) can drop that
  //   role without an error: on gcore's DeepSeek endpoint every one-shot call
  //   ran with no system prompt, so correlation got prose instead of JSON.
  // - Do not send OpenAI's `store` field to custom endpoints: LiteLLM 1.108.0
  //   rejects every request to an ollama_chat/ model with 400
  //   UnsupportedParamsError ['store'] unless the proxy sets drop_params.
  const compatFlags: Record<string, unknown> = {};
  if (provider === "custom") {
    compatFlags.supportsLongCacheRetention = false;
    compatFlags.supportsDeveloperRole = false;
    compatFlags.supportsStore = false;
  }
  if (provider === "ant-ling") {
    compatFlags.supportsStore = false;
    compatFlags.supportsDeveloperRole = false;
    compatFlags.supportsReasoningEffort = false;
    compatFlags.maxTokensField = "max_tokens";
    compatFlags.supportsLongCacheRetention = false;
    compatFlags.thinkingFormat = "deepseek";
  }
  if (apiType === "anthropic-messages" && ADAPTIVE_THINKING_REQUIRED_PROVIDERS.has(provider)) {
    compatFlags.forceAdaptiveThinking = true;
  }
  const compat = Object.keys(compatFlags).length > 0 ? compatFlags : undefined;

  return {
    id: modelId,
    name: modelId,
    api: apiType,
    // Use the runtime id, not the Akmatori provider name: the runtime
    // credential and provider registration are keyed by it.
    provider: runtimeProviderId(provider),
    baseUrl: baseUrl || synthesizedBaseUrl(provider, apiType, modelId),
    reasoning: true,
    input: ["text"],
    cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
    contextWindow: 128_000,
    maxTokens: 16_384,
    ...(compat ? { compat } : {}),
    // Declare Anthropic's 5-minute cache tier for an unlisted Claude id. pi's
    // own warming decision skips it (a synthesized spec costs 0), but without
    // a cache lifetime pi never asks an operator extension's
    // `cache_warming_decision` handler either.
    ...(apiType === "anthropic-messages" ? { promptCache: { short: 300 } } : {}),
    // Last: a retired catalog model keeps its own cache tiers and prices.
    ...RETIRED_CATALOG_MODELS[`${provider}/${modelId}`],
  } as Model<any>;
}
// ---------------------------------------------------------------------------
// Provider ids and credential scrubbing
// ---------------------------------------------------------------------------

/**
 * Provider → env var name used by pi-ai's env-api-keys resolver. Mirrors the
 * single-key mapping from
 * @earendil-works/pi-ai/dist/env-api-keys.js#getApiKeyEnvVars. The worker
 * never sets these (the parent session holds its key in memory), but an
 * operator may set them on the container, so the bash tool strips them.
 * Only includes providers Akmatori actually configures.
 */
const PROVIDER_ENV_KEY: Record<string, string> = {
  anthropic: "ANTHROPIC_API_KEY",
  openai: "OPENAI_API_KEY",
  google: "GEMINI_API_KEY",
  openrouter: "OPENROUTER_API_KEY",
  nvidia: "NVIDIA_API_KEY",
  minimax: "MINIMAX_API_KEY",
  "ant-ling": "ANT_LING_API_KEY",
};

/**
 * Providers that use the Anthropic Messages API wire format but are NOT
 * native Anthropic — their endpoints require effort-based adaptive thinking
 * (forceAdaptiveThinking: true) rather than the older budget-based interleaved
 * thinking with the `interleaved-thinking` beta header, which they do not
 * support. Native Anthropic models only carry this flag when the SDK
 * explicitly marks them; we must not add it to unmarked built-ins.
 */
const ADAPTIVE_THINKING_REQUIRED_PROVIDERS = new Set(["minimax"]);

/**
 * Provider id the pi runtime uses for "custom" UI selections. A dedicated id
 * keeps akmatori's registration apart from any `custom` provider pi or an
 * operator may define.
 */
const AKMATORI_CUSTOM_PROVIDER_KEY = "akmatori-custom" as const;

/**
 * Map an Akmatori provider name to the provider id used by the pi runtime.
 *
 * Only "custom" is renamed, to the dedicated slot above. Use it for the
 * resolved model, the runtime credential and the provider registration alike:
 * pi looks up auth by the provider id on the model.
 */
function runtimeProviderId(provider: string): string {
  return provider === "custom" ? AKMATORI_CUSTOM_PROVIDER_KEY : provider;
}

/**
 * Legacy env var that older workers set for the custom provider's key. Still
 * stripped at the bash boundary in case an operator sets it.
 */
const AKMATORI_CUSTOM_API_KEY_ENV = "AKMATORI_CUSTOM_PROVIDER_API_KEY" as const;

/**
 * Additional credential-bearing env vars pi itself recognizes but akmatori
 * never sets. `ANTHROPIC_AUTH_TOKEN` (pi 0.82.1) authenticates against
 * Anthropic-compatible gateways with `Authorization: Bearer` — an operator
 * running an on-prem gateway may well set it on the agent container. We do not
 * populate it, but we must still strip it at the bash boundary so it cannot be
 * read back out through tool output.
 */
const EXTRA_CREDENTIAL_ENV_VARS: readonly string[] = [
  "ANTHROPIC_AUTH_TOKEN",
  // Every other credential env var pi-ai 1.7.0 reads (dist/env-api-keys.js),
  // also for providers Akmatori does not configure: an operator may set any of
  // them on the container. tests/agent-runner.test.ts fails when a pi bump
  // adds a name that is missing here.
  "AI_GATEWAY_API_KEY", "ANTHROPIC_OAUTH_TOKEN", "AWS_BEARER_TOKEN_BEDROCK", "AWS_SECRET_ACCESS_KEY", "AZURE_OPENAI_API_KEY",
  "BASETEN_API_KEY", "CEREBRAS_API_KEY", "CLOUDFLARE_API_KEY", "COPILOT_GITHUB_TOKEN",
  "DEEPSEEK_API_KEY", "FIREWORKS_API_KEY", "GOOGLE_CLOUD_API_KEY", "GROQ_API_KEY", "HF_TOKEN",
  "KIMI_API_KEY", "META_API_KEY", "MINIMAX_CN_API_KEY", "MISTRAL_API_KEY", "MOONSHOT_API_KEY",
  "OPENCODE_API_KEY", "QWEN_TOKEN_PLAN_API_KEY", "QWEN_TOKEN_PLAN_CN_API_KEY",
  "QWEN_TOKEN_PLAN_INDIVIDUAL_API_KEY", "QWEN_TOKEN_PLAN_INDIVIDUAL_CN_API_KEY",
  "QWEN_TOKEN_PLAN_TEAM_API_KEY", "QWEN_TOKEN_PLAN_TEAM_CN_API_KEY", "RADIUS_API_KEY",
  "TOGETHER_API_KEY", "TYPESAFE_API_KEY", "XAI_API_KEY", "XIAOMI_API_KEY",
  "XIAOMI_TOKEN_PLAN_AMS_API_KEY", "XIAOMI_TOKEN_PLAN_CN_API_KEY", "XIAOMI_TOKEN_PLAN_SGP_API_KEY",
  "ZAI_API_KEY", "ZAI_CODING_CN_API_KEY",
];

/**
 * Env var names that may carry a provider API key in this process. Bash
 * spawns inherit process.env by default (pi-mono's getShellEnv() spreads it),
 * so without scrubbing, a prompt-injected `env` or `echo $ANTHROPIC_API_KEY`
 * tool call would exfiltrate an operator-set key through tool output. The
 * variables stay in this process's env and are stripped only on the bash
 * boundary.
 */
const PROVIDER_API_KEY_ENV_VARS: readonly string[] = [
  ...Object.values(PROVIDER_ENV_KEY),
  AKMATORI_CUSTOM_API_KEY_ENV,
  ...EXTRA_CREDENTIAL_ENV_VARS,
];

function scrubProviderApiKeysFromEnv(env: NodeJS.ProcessEnv): NodeJS.ProcessEnv {
  const out = { ...env };
  for (const name of PROVIDER_API_KEY_ENV_VARS) {
    delete out[name];
  }
  return out;
}

/**
 * The subset of ModelRuntime this module needs to register a provider. Kept
 * structural so tests can supply a fake without constructing a real runtime.
 */
export interface ProviderRegisteringRuntime {
  getAuth(model: Model<any>): Promise<unknown>;
  registerProvider(providerId: string, config: Record<string, unknown>): void;
  // pi 0.84.0 changed the third argument from catalog-refresh options to auth
  // cancellation options (`AuthOperationOptions`). Mirror that here — a stale
  // shape would typecheck locally while diverging from the real runtime.
  setRuntimeApiKey(
    providerId: string,
    apiKey: string,
    options?: { signal?: AbortSignal },
  ): Promise<void>;
}

/**
 * Make the parent runtime able to authenticate `model`'s provider.
 *
 * pi resolves auth through the provider *registry*, not the credential store:
 * `Models.getAuth` bails with `if (!providers.get(id)) return undefined` before
 * it ever looks at credentials. `setRuntimeApiKey` only stores a credential —
 * it does not create a provider entry. Our parent runtime is built with
 * `modelsPath: null`, so the only providers it knows are pi's built-ins, and
 * `custom` is not one of them.
 *
 * The result was that an operator-configured custom endpoint failed its very
 * first turn with "No API key found for custom" while the key sat unused in
 * memory — one-shot calls kept working because they pass `apiKey` straight to
 * `complete()` and never consult the runtime.
 *
 * Probing with getAuth first keeps this self-limiting: built-in providers are
 * left untouched, and it degrades to a no-op if pi ever ships `custom` itself.
 */
export async function ensureProviderAuthResolvable(
  runtime: ProviderRegisteringRuntime,
  provider: string,
  apiKey: string,
  model: Model<any>,
): Promise<boolean> {
  let resolved: unknown;
  try {
    resolved = await runtime.getAuth(model);
  } catch (err) {
    // The probe runs for every provider, including the built-ins that already
    // work. If it ever throws, fall back to the pre-fix behaviour rather than
    // letting a diagnostic turn a narrow bug into an outage for everyone.
    console.warn(
      `[agent-runner] provider auth probe failed for "${provider}": ${(err as Error).message}`,
    );
    return false;
  }
  if (resolved) {
    return false;
  }
  runtime.registerProvider(provider, {
    name: provider,
    ...(model.baseUrl ? { baseUrl: model.baseUrl } : {}),
    api: model.api,
    models: [
      {
        id: model.id,
        name: model.name ?? model.id,
        api: model.api,
        ...(model.baseUrl ? { baseUrl: model.baseUrl } : {}),
        reasoning: model.reasoning ?? true,
        input: model.input ?? ["text"],
        cost: model.cost ?? { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
        contextWindow: model.contextWindow ?? 128_000,
        maxTokens: model.maxTokens ?? 16_384,
        ...(model.thinkingLevelMap ? { thinkingLevelMap: model.thinkingLevelMap } : {}),
        ...((model as { compat?: unknown }).compat
          ? { compat: (model as { compat?: unknown }).compat }
          : {}),
      },
    ],
  });
  // Re-assert the key so the runtime's snapshot (auth + available models) is
  // rebuilt with the provider now present. No third argument: pi 0.84.0 stopped
  // accepting catalog-refresh options here, and offline startup is guaranteed by
  // `allowModelNetwork: false` at ModelRuntime.create() instead.
  await setRuntimeApiKeyTolerantly(runtime, provider, apiKey);
  return true;
}

/**
 * Install a runtime API key, tolerating a post-commit synchronization failure.
 *
 * pi 0.84.0 routes `setRuntimeApiKey` through `synchronizeCredentialState`, which
 * can raise `CredentialSynchronizationError` — defined as "credential changes
 * that commit successfully but fail to synchronize local model state". The
 * credential is therefore already in place, and this call sits on the critical
 * path of every incident, so letting the throw escape would fail investigations
 * for a non-fatal bookkeeping problem.
 */
export async function setRuntimeApiKeyTolerantly(
  runtime: Pick<ProviderRegisteringRuntime, "setRuntimeApiKey">,
  provider: string,
  apiKey: string,
): Promise<void> {
  try {
    await runtime.setRuntimeApiKey(provider, apiKey);
  } catch (err) {
    // Matched by name rather than `instanceof`: the class is only reachable
    // through the package root, which the worker's tests replace with a mock,
    // and a duplicated package instance would defeat an identity check anyway.
    // pi sets `name` explicitly in the constructor.
    if ((err as Error)?.name !== "CredentialSynchronizationError") {
      throw err;
    }
    console.warn(
      `[agent-runner] credential state for "${provider}" committed but did not synchronize: ${(err as Error).message}`,
    );
  }
}

/** Give the runtime the credential (and the provider entry) that `model` needs. */
async function authorizeModel(
  modelRuntime: ModelRuntime,
  settings: LLMSettings,
  model: Model<any>,
): Promise<void> {
  if (settings.provider === CODEX_PROVIDER) {
    await resolveCodexAccessToken(modelRuntime, model);
    return;
  }
  const runtime = modelRuntime as unknown as ProviderRegisteringRuntime;
  const providerId = runtimeProviderId(settings.provider);
  await setRuntimeApiKeyTolerantly(runtime, providerId, settings.api_key);
  if (await ensureProviderAuthResolvable(runtime, providerId, settings.api_key, model)) {
    console.log(`[agent-runner] registered provider "${providerId}" on the parent runtime (not a pi built-in)`);
  }
}

// ---------------------------------------------------------------------------
// AgentRunner
// ---------------------------------------------------------------------------

export class AgentRunner {
  private readonly mcpGatewayUrl: string;
  private readonly skillsDir?: string;
  private readonly codemode: boolean;
  private activeSessions = new Map<string, AgentSession>();

  constructor(config: AgentRunnerConfig) {
    this.mcpGatewayUrl = config.mcpGatewayUrl;
    this.skillsDir = config.skillsDir;
    this.codemode = config.codemode ?? false;
  }

  /**
   * Execute a new agent session for an incident.
   */
  async execute(params: ExecuteParams): Promise<ExecuteResult> {
    return this.runWithFallback(params, (p, ownerCheck, sessionFallback) =>
      this.runSession(p, p.task, false, ownerCheck, sessionFallback));
  }

  /**
   * Resume an existing session with a follow-up message.
   */
  async resume(params: ResumeParams): Promise<ExecuteResult> {
    return this.runWithFallback(params, (p, ownerCheck, sessionFallback) =>
      this.runSession(p, p.message, true, ownerCheck, sessionFallback));
  }

  /**
   * Run on the primary LLM; when it fails with a transient provider error
   * (after pi's own retries) and a fallback config is set, run the same
   * request again on the fallback in a fresh session (resume: the session
   * file the primary attempt left).
   *
   * The fresh session does not know what the primary attempt did, so it is
   * used only when that attempt ran no side-effect tool: a tool may have
   * changed something (an ssh command, a restart), and replaying the task
   * could repeat it. After such a tool, runSession continues in the SAME
   * session on the fallback model, because the session keeps the record of
   * the finished tool calls (#125). If that switch fails, the run ends with
   * the primary's error.
   *
   * Skips the primary at once while the shared circuit breaker is open. No
   * fallback config → exactly the old single-attempt behaviour.
   */
  private async runWithFallback<P extends ExecuteParams | ResumeParams>(
    params: P,
    run: RunAttempt<P>,
  ): Promise<ExecuteResult> {
    const primary = params.llmSettings;
    const fallback = params.fallbackLlmSettings;
    const previous = this.runTokens.get(params.incidentId);
    if (previous) {
      previous.cancelled = true;
      previous.replaced = true;
    }
    if (!fallback) {
      return withUsed(await run(params), usedInfo(primary));
    }
    // The token marks the scope busy for the WHOLE run, including the gap
    // between the primary session ending and the fallback session
    // registering: hasActiveSession() stays true, so a replacement launch or
    // cancel_incident reaches cancel(), which flags the token.
    const token: RunToken = { cancelled: false, replaced: false };
    this.runTokens.set(params.incidentId, token);
    try {
      return await this.attemptWithFallback(params, run, primary, fallback, token);
    } finally {
      if (this.runTokens.get(params.incidentId) === token) {
        this.runTokens.delete(params.incidentId);
      }
    }
  }

  private async attemptWithFallback<P extends ExecuteParams | ResumeParams>(
    params: P,
    run: RunAttempt<P>,
    primary: LLMSettings,
    fallback: LLMSettings,
    token: RunToken,
  ): Promise<ExecuteResult> {
    const key = llmKey(primary);
    const ownerCheck = () => !token.cancelled;

    if (primaryBreaker.shouldSkipPrimary(key)) {
      const notice = skipNotice(primary, fallback, primaryBreaker.failures(key));
      console.warn(`[agent-runner] incident ${params.incidentId}: ${notice}`);
      params.onOutput(`\n⚠️ ${notice}\n`);
      // Only the fallback session registers, so it resolves the launch chain.
      const result = await run({ ...params, llmSettings: fallback }, ownerCheck);
      return withUsed(result, usedInfo(fallback, primary, "primary skipped: circuit breaker open"));
    }

    // The session reports the failure itself when it may continue on the
    // fallback, so the breaker does not wait for the end of the run.
    let failureRecorded = false;
    const recordPrimaryFailure = () => {
      if (failureRecorded) return;
      failureRecorded = true;
      primaryBreaker.recordFailure(key);
    };

    let first: ExecuteResult;
    try {
      first = await run(params, ownerCheck, {
        settings: fallback,
        onPrimaryFailure: recordPrimaryFailure,
        isReplaced: () => token.replaced,
      });
    } catch (err) {
      // A Codex config without a usable token throws before its session
      // exists: no tool ran, and the fallback uses other credentials.
      if (!isCodexAuthError(err)) {
        // shouldSkipPrimary() may have given this attempt the half-open probe.
        primaryBreaker.releaseProbe(key);
        throw err;
      }
      primaryBreaker.recordFailure(key);
      if (token.cancelled) throw err;
      const reason = shortError(err.message);
      const notice = switchNotice(primary, fallback, reason);
      console.warn(`[agent-runner] incident ${params.incidentId}: ${notice}`);
      params.onOutput(`\n⚠️ ${notice}\n`);
      // No primary session registered, so the fallback resolves the launch chain.
      const result = await run({ ...params, llmSettings: fallback }, ownerCheck);
      return withUsed(
        { ...result, full_log: `⚠️ ${notice}\n${result.full_log}` },
        usedInfo(fallback, primary, reason),
      );
    }
    // The session continued on the fallback after the primary failed; the
    // result already names both configs.
    if (first.llm_fallback_from) return first;
    if (!first.error) {
      primaryBreaker.recordSuccess(key);
      return withUsed(first, usedInfo(primary));
    }
    if (!isFallbackEligibleError(first.error)) {
      // Not an outage (bad key, bad request): the breaker learns nothing.
      primaryBreaker.releaseProbe(key);
      return withUsed(first, usedInfo(primary));
    }
    recordPrimaryFailure();
    // Cancelled, or replaced by a newer launch for the same scope: the API
    // no longer waits for this run, so do not start a second attempt.
    if (token.cancelled) {
      return withUsed(first, usedInfo(primary));
    }

    const reason = shortError(first.error);
    const toolCalls = first.tool_calls ?? 0;
    if (toolCalls > 0) {
      const notice = noReplayNotice(primary, fallback, reason, toolCalls);
      console.warn(`[agent-runner] incident ${params.incidentId}: ${notice}`);
      params.onOutput(`\n⚠️ ${notice}\n`);
      return withUsed({ ...first, full_log: `${first.full_log}\n⚠️ ${notice}\n` }, usedInfo(primary));
    }

    const notice = switchNotice(primary, fallback, reason);
    console.warn(`[agent-runner] incident ${params.incidentId}: ${notice}`);
    params.onOutput(`\n⚠️ ${notice}\n`);
    // The primary session already resolved the launch chain.
    const second = await run({ ...params, llmSettings: fallback, onRegistered: undefined }, ownerCheck);
    return withUsed(
      {
        ...second,
        full_log: `${first.full_log}\n⚠️ ${notice}\n${second.full_log}`,
        // The run's cost and time include the failed primary attempt.
        tokens_used: first.tokens_used + second.tokens_used,
        execution_time_ms: first.execution_time_ms + second.execution_time_ms,
        input_tokens: (first.input_tokens ?? 0) + (second.input_tokens ?? 0),
        output_tokens: (first.output_tokens ?? 0) + (second.output_tokens ?? 0),
        cache_read_tokens: (first.cache_read_tokens ?? 0) + (second.cache_read_tokens ?? 0),
        cache_write_tokens: (first.cache_write_tokens ?? 0) + (second.cache_write_tokens ?? 0),
        cost_usd: (first.cost_usd ?? 0) + (second.cost_usd ?? 0),
        last_skill: second.last_skill ?? first.last_skill,
      },
      usedInfo(fallback, primary, reason),
    );
  }

  /** In-flight fallback-enabled runs per scope; see runWithFallback. */
  private runTokens = new Map<string, RunToken>();

  /**
   * Common session setup and execution logic shared by execute() and resume().
   */
  private async runSession(
    params: ExecuteParams | ResumeParams,
    promptText: string,
    isResume: boolean,
    /**
     * False once the run was cancelled or replaced (fallback-enabled runs
     * only). Checked after registration, before the prompt, so a session
     * whose bootstrap raced a cancel never starts work.
     */
    ownerCheck?: () => boolean,
    /** Set for the primary attempt of a run that has a fallback config. */
    sessionFallback?: SessionFallback,
  ): Promise<ExecuteResult> {
    const startTime = Date.now();

    // Set up proxy env vars before creating session
    applyProxyConfig(params.proxyConfig);

    // Auth & model runtime. `setRuntimeApiKey` stores the operator key in an
    // in-memory RuntimeCredentials overlay: never written to auth.json and taken
    // literally (no `$ENV` resolution), so keys containing `$` stay safe.
    // `modelsPath: null` keeps this parent runtime from reading agentDir
    // models.json (the parent drives the session with the explicit `model`
    // object resolved below); `allowModelNetwork: false` keeps startup offline —
    // since pi 0.84.0 that flag is the *only* thing gating network access here,
    // because setRuntimeApiKey no longer accepts catalog-refresh options.
    const model = resolveModel(
      params.llmSettings.provider,
      params.llmSettings.model,
      params.llmSettings.base_url,
    );
    // The session keeps one runtime, so a Codex fallback needs the Codex
    // credential file from the start. Runtime API keys work on it as usual.
    const usesCodex = [params.llmSettings, sessionFallback?.settings].some(
      (settings) => settings?.provider === CODEX_PROVIDER,
    );
    const modelRuntime = usesCodex
      ? await createCodexRuntime(true)
      : await ModelRuntime.create({ modelsPath: null, allowModelNetwork: false });
    await authorizeModel(modelRuntime, params.llmSettings, model);

    const thinkingLevel = mapThinkingLevel(params.llmSettings.thinking_level);

    // Session management: persist to disk so resume can restore conversation history.
    // For resume, use continueRecent to load the most recent session from the
    // incident's workspace directory. For new sessions, create a fresh one.
    //
    // Deterministic session IDs (pi-mono 0.58.0): For new sessions, we call
    // newSession({ id: incidentId }) to use the incident UUID as the pi-mono
    // session ID. This eliminates the separate incident_id ↔ session_id mapping
    // and makes debugging/audit simpler (grep by incident UUID finds everything).
    //
    // sessionDir (pi-mono 0.63.0): We pass a dedicated .sessions subdirectory
    // to isolate pi-mono session JSONL files from the agent's workspace files
    // (tool outputs, runbooks, SKILL.md, etc.). This makes cleanup easier and
    // avoids cluttering the workspace root with encoded-cwd session directories.
    const sessionDir = path.join(params.workDir, ".sessions");
    const sessionManager = isResume
      ? SessionManager.continueRecent(params.workDir, sessionDir)
      : SessionManager.create(params.workDir, sessionDir);
    if (!isResume) {
      sessionManager.newSession({ id: params.incidentId });
    }
    const settingsManager = SettingsManager.inMemory({
      retry: { provider: DEFAULT_PROVIDER_RETRY },
      // pi 1.5.1 changed the default to "idle": it keeps warming the prompt
      // cache for up to 30 minutes AFTER the run, in case the user continues.
      // A worker session is never continued, so those warms are paid for
      // nothing — and they arrive after we stop counting usage. "streaming"
      // warms only while the run is in progress (long tool calls).
      cacheWarming: "streaming",
      // `+codemode` adds pi's codemode tool to the default built-in set
      // without touching the rest (0.99.0 `+name` syntax); customTools are
      // unaffected by defaultTools since 0.84.2.
      ...(this.codemode ? { defaultTools: ["+codemode"] } : {}),
      // pi's default "auto" tries a WebSocket first for Codex. Use SSE, like
      // one-shot calls: it is plain fetch through the dispatcher that
      // applyProxyConfig sets, so a proxied worker does not wait for a
      // WebSocket connect timeout first. Only the Codex API reads this.
      // Compaction ignores it; createCodexRuntime() covers those requests.
      ...(usesCodex ? { transport: "sse" as const } : {}),
    });

    // Create resource loader with skills directory for pi-mono's native skill system.
    // This discovers SKILL.md files and includes name+description in the system prompt,
    // loading full content on-demand when the agent invokes a skill.
    // Use skillsOverride to filter to only enabled skills — disabled skills may still
    // have SKILL.md files on disk but should not be available to the agent.
    //
    // Extensions stay enabled so operator extensions from
    // ~/.pi/agent/extensions (the akmatori_data/extensions mount) load.
    const enabledSkillNames = params.enabledSkills;
    const resourceLoader = new DefaultResourceLoader({
      cwd: params.workDir,
      agentDir: getAgentDir(),
      additionalSkillPaths: this.skillsDir ? [this.skillsDir] : [],
      // SDK sessions do not load pi's built-in extensions; codemode must be
      // added explicitly. `models: false` keeps the model catalog and
      // classifier API out of scripts — incidents never need them.
      // The output limit runs for every session: no single tool result may
      // flood the context (see tool-output-limit.ts).
      extensionFactories: [
        createToolOutputLimitExtension({ workDir: params.workDir }),
        createToolNotFoundHintExtension(),
        ...(this.codemode ? [createCodemodeExtension({ mode: "on", models: false })] : []),
      ],
      // Akmatori's own preamble instead of pi's coding-assistant default.
      systemPrompt: AKMATORI_SYSTEM_PROMPT,
      noExtensions: false,
      noPromptTemplates: true,
      noThemes: true,
      ...(enabledSkillNames && enabledSkillNames.length > 0
        ? {
            skillsOverride: (base) => {
              const allowedSet = new Set(enabledSkillNames);
              return {
                skills: base.skills.filter((s) => allowedSet.has(s.name)),
                diagnostics: base.diagnostics,
              };
            },
          }
        : {}),
    });
    await resourceLoader.reload();
    // Surface extension load failures (operator extension syntax error, missing
    // dependency) as a startup signal instead of a silently missing tool.
    const extResult = resourceLoader.getExtensions();
    for (const extErr of extResult.errors ?? []) {
      console.warn(`[agent-runner] extension load error path=${extErr.path}: ${extErr.error}`);
    }

    // Create a typed bash ToolDefinition with spawnHook to inject MCP Gateway
    // env vars per-session, and promptGuidelines for system prompt inclusion.
    // Using createBashToolDefinition() (pi-mono 0.62.0+) returns a proper
    // ToolDefinition with typed promptGuidelines instead of requiring `as any`.
    // Passed via customTools so AgentSession picks up both the spawnHook and
    // the guidelines (the built-in bash tool is overridden by name match).
    //
    // We scrub provider API key env vars from the spawned shell so a
    // prompt-injected `env`/`curl $ANTHROPIC_API_KEY ...` cannot exfiltrate
    // the operator's LLM credentials via tool output.
    const bashToolDef = createBashToolDefinition(params.workDir, {
      spawnHook: (ctx) => ({
        ...ctx,
        env: {
          ...scrubProviderApiKeysFromEnv(ctx.env),
          MCP_GATEWAY_URL: this.mcpGatewayUrl,
          INCIDENT_ID: params.incidentId,
          ...(params.runId ? { AKMATORI_RUN_ID: params.runId } : {}),
        },
      }),
    });
    bashToolDef.promptGuidelines = BASH_TOOL_GUIDELINES;

    // Create gateway client for this session and register gateway tools as custom tools.
    const toolAllowlist = params.toolAllowlist;
    const gatewayClient = new GatewayClient({
      gatewayUrl: this.mcpGatewayUrl,
      incidentId: params.incidentId,
      runId: params.runId,
      workDir: params.workDir,
      toolAllowlist,
    });
    const gatewayToolCtx = { client: gatewayClient };
    const gatewayCallTool = createGatewayCallTool(gatewayToolCtx);
    const listToolsForToolTypeTool = createListToolsForToolTypeTool(gatewayToolCtx);
    const getToolDetailTool = createGetToolDetailTool(gatewayToolCtx);
    const listToolTypesTool = createListToolTypesTool(gatewayToolCtx);
    const executeScriptTool = createExecuteScriptTool({
      client: gatewayClient,
      workDir: params.workDir,
    });
    // Codemode spike: the script-only gateway_fetch tool (exposure "codemode")
    // plus a hint on gateway_call so the model knows the parallel path exists.
    const codemodeTools = this.codemode ? [createGatewayFetchTool(gatewayToolCtx)] : [];
    if (this.codemode) {
      gatewayCallTool.promptGuidelines = [
        ...(gatewayCallTool.promptGuidelines ?? []),
        "For batch work across many hosts or large result sets, prefer the codemode tool: write JavaScript that calls `await tools.gateway_fetch({ tool_name, args, instance })` (complete result, no file) — in parallel with Promise.allSettled when calls are independent — reduce the data in the script and return only what matters.",
      ];
    }

    const { session } = await createAgentSession({
      cwd: params.workDir,
      modelRuntime,
      model,
      thinkingLevel,
      // bashToolDef has specific type parameters (BashToolDetails, BashRenderState)
      // that are contravariant with ToolDefinition<TSchema, unknown, any> via renderCall/renderResult.
      // The cast is safe — AgentSession only reads name, execute, promptGuidelines, promptSnippet.
      customTools: [bashToolDef as unknown as import("@earendil-works/pi-coding-agent").ToolDefinition, gatewayCallTool, listToolsForToolTypeTool, getToolDetailTool, listToolTypesTool, executeScriptTool, ...codemodeTools],
      resourceLoader,
      sessionManager,
      settingsManager,
    });

    // Sampling overrides for the agent loop. pi-agent-core's createLoopConfig
    // carries no temperature/maxTokens at all — it forwards `agent.onPayload`
    // to every request instead — so this hook is the only place the operator's
    // settings can reach a provider on the agent path. Left unset (undefined)
    // when nothing is configured, which keeps requests byte-identical to the
    // pre-feature behaviour.
    const samplingHookFor = (settings: LLMSettings) =>
      createSamplingPayloadHook(
        pickSamplingParams(settings),
        (message) => console.warn(`[agent-runner] incident ${params.incidentId}: ${message}`),
      );
    // Replaced when the session continues on the fallback LLM.
    let samplingHook = samplingHookFor(params.llmSettings);
    if (samplingHook || sessionFallback) {
      // createAgentSession already installs an onPayload of its own that
      // dispatches the `before_provider_request` extension event, so this must
      // chain rather than assign — a bare assignment would silently drop that
      // event for the whole session. Extensions transform the payload first;
      // the operator's sampling settings are applied to their result and win.
      const upstream = session.agent.onPayload;
      session.agent.onPayload = async (payload: unknown, model: unknown) => {
        const base = (await upstream?.(payload, model as never)) ?? payload;
        return samplingHook?.(base, model) ?? base;
      };
    }

    // A cancel or a replacement launch that arrived while this session was
    // bootstrapping (possible for a fallback attempt) must not start work.
    // Checked BEFORE registration: a stale session must never take (and on
    // cleanup delete) the activeSessions slot of the run that replaced it.
    if (ownerCheck && !ownerCheck()) {
      try {
        await session.abort();
      } catch {
        // best effort
      }
      return {
        session_id: session.sessionId,
        response: "",
        full_log: "",
        error: "Execution cancelled",
        tokens_used: 0,
        execution_time_ms: Date.now() - startTime,
      };
    }

    this.activeSessions.set(params.incidentId, session);
    // Signal the orchestrator that this launch has registered so it can
    // release the per-incident launch chain. Subsequent launches that were
    // queued behind us now see a populated activeSessions slot and their
    // abortInFlightSession can target this session instead of no-op'ing.
    params.onRegistered?.();

    // Accumulate response and token usage
    let responseText = "";
    let fullLog = "";
    const usageTotals: UsageTotals = {
      totalTokens: 0,
      input: 0,
      output: 0,
      cacheRead: 0,
      cacheWrite: 0,
      costUsd: 0,
    };
    const toolTraces = new Map<string, ToolExecutionTrace>();
    const thinkingBuffers = new Map<number, string>();

    let lastErrorMessage = "";
    // The last prompt was aborted: by session.abort(), or by an extension's
    // ctx.abort(), which does not cancel the run token. The stop reason cannot
    // tell: an abort during a retry wait or at agent_end leaves it unchanged.
    let promptAborted = false;
    let lastSkillName: string | undefined;
    // Tool calls that can change something (see READ_ONLY_TOOLS); a fallback
    // replay is safe only while this stays 0.
    let sideEffectToolCalls = 0;
    // Set once the fallback model took over this session.
    let fallbackUsed: LLMUsedInfo | undefined;
    const owned = () => ownerCheck?.() ?? true;
    // A replaced run can end after its replacement, and both write to the same
    // file. A run that was only cancelled still exports.
    const exportSession = () =>
      sessionFallback?.isReplaced() ? undefined : this.exportSession(sessionManager, params.workDir);
    const unsubscribe = session.subscribe((event: AgentSessionEvent) => {
      params.onEvent?.(event);

      // pi awaits input handlers and auth before it marks a run active, and
      // session.abort() does nothing until then. A run cancelled or replaced
      // in that gap stops here: pi emits both events before the request.
      if (
        fallbackUsed &&
        (event.type === "agent_start" || event.type === "compaction_start") &&
        !owned()
      ) {
        session.abort().catch(() => {}); // not awaited: it waits for this run to end
      }

      if (event.type === "agent_settled") promptAborted = event.aborted;

      // Track the last skill the agent consulted: pi-mono skills are invoked
      // by reading <skillsDir>/<name>/SKILL.md with the read tool. Latched on
      // tool_execution_start so even an aborted run keeps the observation.
      if (event.type === "tool_execution_start" && !READ_ONLY_TOOLS.has(event.toolName)) {
        sideEffectToolCalls++;
      }
      if (event.type === "tool_execution_start" && event.toolName === "read") {
        const args = event.args as Record<string, unknown> | undefined;
        const skill = extractSkillNameFromReadPath(
          this.skillsDir,
          args?.path ?? args?.file_path,
        );
        if (skill) {
          lastSkillName = skill;
        }
      }

      // Capture API-level errors from message_end / turn_end events.
      // The SDK surfaces provider errors (quota, auth, model not found, etc.)
      // as a message with stopReason "error" and an errorMessage field,
      // rather than throwing an exception.
      if (event.type === "message_end" || event.type === "turn_end") {
        const msg = event.message;
        if (msg && "role" in msg && msg.role === "assistant") {
          // An upstream failure that OpenRouter reports as an empty `stop`
          // ends the run quietly in pi 1.9; report it as an error so the run
          // is not a silent success and the fallback can take over.
          const emptyStop = emptyStopFailure(msg as AssistantMessage);
          if (emptyStop) {
            lastErrorMessage = emptyStop;
          } else if (msg.stopReason === "error" && msg.errorMessage) {
            lastErrorMessage = msg.errorMessage;
          } else if (msg.stopReason !== "error") {
            // Clear any previously latched error — a successful retry or
            // subsequent turn means the session recovered from the transient
            // failure and the error should not be propagated.
            lastErrorMessage = "";
          }
        }
      }

      this.handleEvent(event, params.onOutput, (text) => {
        responseText += text;
        fullLog += text;
      }, (text) => {
        fullLog += text;
      }, (usage) => {
        addUsage(usageTotals, usage);
      }, toolTraces, thinkingBuffers);
    });

    try {
      await session.prompt(promptText);

      if (
        sessionFallback &&
        !promptAborted &&
        sideEffectToolCalls > 0 &&
        isFallbackEligibleError(lastErrorMessage)
      ) {
        sessionFallback.onPrimaryFailure();
        const { settings: fallback } = sessionFallback;
        // Checked again after the switch: session.abort() does nothing on an
        // idle session, so only the owner check stops a run that was
        // cancelled or replaced meanwhile.
        const switched =
          owned() &&
          (await this.switchSessionModel(params.incidentId, session, modelRuntime, fallback)) &&
          owned();
        if (switched) {
          samplingHook = samplingHookFor(fallback);
          const reason = shortError(lastErrorMessage);
          const notice = switchNotice(params.llmSettings, fallback, reason);
          console.warn(`[agent-runner] incident ${params.incidentId}: ${notice}`);
          params.onOutput(`\n⚠️ ${notice}\n`);
          fullLog += `\n⚠️ ${notice}\n`;
          fallbackUsed = usedInfo(fallback, params.llmSettings, reason);
          // The primary's partial text is not the fallback's answer.
          responseText = "";
          await session.prompt(CONTINUE_PROMPT);
        }
      }

      // An aborted continuation can end without an error message: without this
      // the cancelled run would be a success.
      const continuationCancelled = fallbackUsed !== undefined && (!owned() || promptAborted);

      const sessionExportPath = exportSession();

      // Use SDK's getLastAssistantText() for a clean final response.
      // The accumulated responseText includes text from ALL turns (e.g.
      // "I'll investigate...", "Let me gather data...") which pollutes the
      // response field. We only want the last assistant message — the actual
      // investigation summary.
      const finalText = finalAssistantText(session.messages) ?? responseText;
      const finalResponse = stripLeadingThoughts(finalText);
      const noReport = finalText.trim() !== "" && finalResponse === "";

      return {
        session_id: session.sessionId,
        response: finalResponse,
        full_log: fullLog,
        // Propagate API-level errors (quota, auth, model not found) even when
        // partial response text was collected from earlier turns.
        error:
          lastErrorMessage ||
          (continuationCancelled ? "Execution cancelled" : undefined) ||
          (noReport ? NO_REPORT_ERROR : undefined),
        tokens_used: usageTotals.totalTokens,
        execution_time_ms: Date.now() - startTime,
        ...usageResultFields(usageTotals),
        session_export: sessionExportPath,
        last_skill: lastSkillName,
        tool_calls: sideEffectToolCalls,
        ...fallbackUsed,
      };
    } catch (err) {
      const sessionExportPath = exportSession();

      return {
        session_id: session.sessionId,
        response: responseText,
        full_log: fullLog,
        error: (err as Error).message,
        tokens_used: usageTotals.totalTokens,
        execution_time_ms: Date.now() - startTime,
        ...usageResultFields(usageTotals),
        session_export: sessionExportPath,
        last_skill: lastSkillName,
        tool_calls: sideEffectToolCalls,
        ...fallbackUsed,
      };
    } finally {
      unsubscribe();
      // Only delete from activeSessions if THIS session is still the current
      // entry. When the orchestrator handles a second new_incident for the
      // same incident_id, it aborts the prior session and stores the
      // replacement here; if the prior session's finally still ran an
      // unconditional delete, it would remove the replacement and the next
      // cancel call would no-op. Same-session compare-and-delete keeps the
      // map honest under back-to-back starts.
      if (this.activeSessions.get(params.incidentId) === session) {
        this.activeSessions.delete(params.incidentId);
      }
    }
  }

  /**
   * Point an idle session at another LLM config: credential, model, thinking
   * level. The conversation stays. Returns false when the config cannot be
   * used (for example no Codex sign-in); the caller then keeps the first error.
   */
  private async switchSessionModel(
    incidentId: string,
    session: AgentSession,
    modelRuntime: ModelRuntime,
    settings: LLMSettings,
  ): Promise<boolean> {
    try {
      const model = resolveModel(settings.provider, settings.model, settings.base_url);
      await authorizeModel(modelRuntime, settings, model);
      await session.setModel(model);
      // After setModel(), which resets the level to pi's default.
      session.setThinkingLevel(mapThinkingLevel(settings.thinking_level));
      return true;
    } catch (err) {
      console.warn(
        `[agent-runner] incident ${incidentId}: could not switch the session to fallback ${describeLLM(settings)}: ${(err as Error).message}`,
      );
      return false;
    }
  }

  /**
   * Cancel an active execution for an incident.
   *
   * Compare-and-delete on the slot: if a replacement run has already
   * installed itself in activeSessions while this cancel awaited
   * session.abort(), do NOT delete — that would untrack the live
   * replacement and let later cancel/supersede requests miss it. The
   * superseded session's own finally block also compare-and-deletes,
   * so the slot still gets cleaned up by whichever owner sees itself
   * still in the map.
   */
  async cancel(incidentId: string): Promise<void> {
    const token = this.runTokens.get(incidentId);
    if (token) token.cancelled = true;
    const session = this.activeSessions.get(incidentId);
    if (session) {
      await session.abort();
      if (this.activeSessions.get(incidentId) === session) {
        this.activeSessions.delete(incidentId);
      }
    }
  }

  /**
   * Clean up all active sessions.
   */
  async dispose(): Promise<void> {
    // First, before any await: session.abort() does nothing on a session that
    // is idle between the primary and the fallback, so only the token stops it.
    for (const token of this.runTokens.values()) token.cancelled = true;
    for (const [id, session] of this.activeSessions) {
      try {
        await session.abort();
      } catch {
        // ignore errors during cleanup
      }
    }
    this.activeSessions.clear();
  }

  /**
   * Check if an incident has an active session.
   */
  hasActiveSession(incidentId: string): boolean {
    return this.activeSessions.has(incidentId) || this.runTokens.has(incidentId);
  }

  // -------------------------------------------------------------------------
  // Private helpers
  // -------------------------------------------------------------------------

  /**
   * Export the session as JSONL to {workDir}/session_export.jsonl for
   * post-mortem analysis. Copies the pi-mono session file (already JSONL
   * format) to a well-known location. Returns the export path on success,
   * or undefined if export fails (non-fatal).
   */
  private exportSession(
    sessionManager: SessionManager,
    workDir: string,
  ): string | undefined {
    try {
      const sessionFile = sessionManager.getSessionFile();
      if (!sessionFile) return undefined;

      const exportPath = path.join(workDir, "session_export.jsonl");
      fs.copyFileSync(sessionFile, exportPath);
      return exportPath;
    } catch {
      // Export failure is non-fatal — the investigation result is more important
      return undefined;
    }
  }

  /**
   * Handle a pi-mono session event, dispatching to appropriate callbacks.
   */
  private handleEvent(
    event: AgentSessionEvent,
    onOutput: (text: string) => void,
    onResponseText: (text: string) => void,
    onLogText: (text: string) => void,
    onUsage: (usage: RunUsage) => void,
    toolTraces: Map<string, ToolExecutionTrace>,
    thinkingBuffers: Map<number, string>,
  ): void {
    switch (event.type) {
      case "message_update": {
        const assistantEvent = event.assistantMessageEvent;
        if (assistantEvent.type === "text_delta") {
          onOutput(assistantEvent.delta);
          onResponseText(assistantEvent.delta);
        } else if (assistantEvent.type === "thinking_start") {
          thinkingBuffers.set(assistantEvent.contentIndex, "");
        } else if (assistantEvent.type === "thinking_delta") {
          const current = thinkingBuffers.get(assistantEvent.contentIndex) ?? "";
          thinkingBuffers.set(assistantEvent.contentIndex, current + assistantEvent.delta);
        } else if (assistantEvent.type === "thinking_end") {
          const thought = (thinkingBuffers.get(assistantEvent.contentIndex) ?? assistantEvent.content ?? "").trim();
          thinkingBuffers.delete(assistantEvent.contentIndex);
          if (thought) {
            const thoughtLine = `\n🤔 ${thought}\n`;
            onOutput(thoughtLine);
            onLogText(thoughtLine);
          }
        }
        break;
      }

      case "tool_execution_start": {
        toolTraces.set(event.toolCallId, {
          toolName: event.toolName,
          args: event.args,
          updates: [],
        });
        const startLine = `\n🛠️ Running: ${event.toolName}\n`;
        onOutput(startLine);
        onLogText(startLine);
        break;
      }

      case "tool_execution_update": {
        const trace: ToolExecutionTrace = toolTraces.get(event.toolCallId) ?? {
          toolName: event.toolName,
          args: event.args,
          updates: [],
        };
        const updateText = extractToolText(event.partialResult);
        if (updateText) {
          trace.updates.push(updateText);
        }
        toolTraces.set(event.toolCallId, trace);
        break;
      }

      case "tool_execution_end": {
        const trace = toolTraces.get(event.toolCallId);
        const status = event.isError ? "❌ Failed:" : "✅ Ran:";
        const argsText = formatToolArgs(trace?.args);
        const outputText = formatToolOutput(trace?.updates ?? [], event.result);

        let resultSummary = `\n${status} ${event.toolName}`;
        if (argsText) {
          resultSummary += `\nArgs:\n${argsText}`;
        }
        if (outputText) {
          resultSummary += `\nOutput:\n${outputText}`;
        }
        resultSummary += "\n";

        onOutput(resultSummary);
        onLogText(resultSummary);
        toolTraces.delete(event.toolCallId);
        break;
      }

      case "turn_end": {
        // Extract token usage from the assistant message
        if (event.message && "usage" in event.message && event.message.usage) {
          onUsage(event.message.usage as RunUsage);
        }
        break;
      }

      case "entry_appended": {
        // Model calls that no assistant message carries, recorded by pi as
        // `usage` session entries: cache-warm requests (kind "cache_warm",
        // during long tool calls under cacheWarming "streaming") and usage an
        // extension adds with `pi.appendUsage()`. pi counts them in its own
        // session stats; count each once here so `agent_runs` cost is
        // complete. Counted from the live event, not from the entries list,
        // for the same reason as compaction below.
        const entry = event.entry as { type?: string; usage?: RunUsage };
        if (entry?.type === "usage" && entry.usage) {
          onUsage(entry.usage);
        }
        break;
      }

      case "compaction_start": {
        const compactLine = `\n📦 Compacting context (${event.reason})...\n`;
        onOutput(compactLine);
        onLogText(compactLine);
        break;
      }

      case "compaction_end": {
        // Compaction runs its own summarization LLM call, which `turn_end`
        // never sees (that only carries assistant-message usage). pi 0.81.0+
        // attributes those tokens to the compaction result, so without this
        // the incidents that actually compact — the long, expensive ones —
        // silently under-report `tokens_used`.
        //
        // Counted here rather than from session entries because this fires
        // once per live compaction: summing `sessionManager.getEntries()`
        // would re-count prior runs' compactions on every resume.
        const compactionUsage = event.result?.usage;
        if (compactionUsage) {
          onUsage(compactionUsage as RunUsage);
        }

        let compactResult: string;
        if (event.aborted) {
          compactResult = "\n📦 Context compaction aborted";
          if (event.errorMessage) {
            compactResult += `: ${event.errorMessage}`;
          }
          if (event.willRetry) {
            compactResult += " (will retry)";
          }
          compactResult += "\n";
        } else {
          compactResult = "\n📦 Context compaction complete\n";
        }
        onOutput(compactResult);
        onLogText(compactResult);
        break;
      }

      case "auto_retry_start": {
        const retryLine = `\n🔄 Retrying (attempt ${event.attempt}/${event.maxAttempts}): ${event.errorMessage}\n`;
        onOutput(retryLine);
        onLogText(retryLine);
        break;
      }

      case "auto_retry_end": {
        if (!event.success) {
          const failLine = `\n🔄 All retries exhausted after ${event.attempt} attempts: ${event.finalError ?? "unknown error"}\n`;
          onOutput(failLine);
          onLogText(failLine);
        }
        break;
      }

      default:
        // Other events (agent_start, agent_end, turn_start, etc.) - no output needed
        break;
    }
  }

}
