/**
 * Test of one LLM configuration (the "Test" button in Settings).
 *
 * Sends one minimal request the way an investigation does: the same proxy
 * setup, model resolution, credential and pi model runtime as AgentRunner. Not
 * the one-shot path: that one bypasses pi's provider registry and may answer
 * from the fallback LLM, so it can work while investigations fail.
 */

import { ModelRuntime } from "@earendil-works/pi-coding-agent";
import { Type } from "typebox";
import { authorizeModel, mapThinkingLevel, resolveModel } from "./agent-runner.js";
import { emptyStopFailure, shortError } from "./llm-fallback.js";
import { applyProxyConfig } from "./proxy.js";
import { createSamplingPayloadHook, pickSamplingParams } from "./sampling.js";
import type { LLMSettings, LLMTestReason, LLMTestResult, ProxyConfig } from "./types.js";

/** Used when the API sends no timeout_ms. */
export const LLM_TEST_TIMEOUT_MS = 30_000;

/** Reaching this limit is a success too. 16 is the lowest value OpenAI accepts. */
const MAX_OUTPUT_TOKENS = 16;
/**
 * On Claude models with a fixed thinking budget, pi adds up to 16k tokens to
 * the limit. pi keeps 1024 of it for the answer and Anthropic rejects a budget
 * below 1024, so 2048 is the smallest round value that works.
 */
const THINKING_BUDGETS = { minimal: 2048, low: 2048, medium: 2048, high: 2048 };

export async function testLLM(
  settings: LLMSettings,
  proxyConfig: ProxyConfig | undefined,
  timeoutMs: number = LLM_TEST_TIMEOUT_MS,
): Promise<LLMTestResult> {
  const deadline = new AbortController();
  const timer = setTimeout(() => deadline.abort(), timeoutMs);
  let error: string | undefined;
  try {
    applyProxyConfig(proxyConfig);
    const model = resolveModel(settings.provider, settings.model, settings.base_url);
    const runtime = await ModelRuntime.create({ modelsPath: null, allowModelNetwork: false });
    await authorizeModel(runtime, settings, model);
    const thinkingLevel = mapThinkingLevel(settings.thinking_level);
    const result = await runtime
      .streamSimple(
        model,
        {
          messages: [{ role: "user", content: "Reply with OK.", timestamp: Date.now() }],
          // Every investigation sends tools, and some models and servers reject them.
          tools: [{ name: "noop", description: "Does nothing.", parameters: Type.Object({}) }],
        },
        {
          maxTokens: MAX_OUTPUT_TOKENS,
          thinkingBudgets: THINKING_BUDGETS,
          maxRetries: 0,
          signal: deadline.signal,
          onPayload: createSamplingPayloadHook(pickSamplingParams(settings)),
          ...(thinkingLevel === "off" ? {} : { reasoning: thinkingLevel }),
        },
      )
      .result();
    error = result.stopReason === "error" || result.stopReason === "aborted"
      ? result.errorMessage || "no error text"
      : emptyStopFailure(result);
  } catch (err) {
    error = (err as Error)?.message || String(err);
  } finally {
    clearTimeout(timer);
  }

  if (deadline.signal.aborted) {
    return failure("timeout", settings, "", timeoutMs);
  }
  if (error === undefined) {
    return { ok: true, message: "The model answered. This configuration works." };
  }
  return failure(classifyLLMError(error), settings, error, timeoutMs);
}

/**
 * Sort a provider error by what the operator has to fix. The input is pi's
 * error text: the HTTP status (first, in parentheses, or as "code" for Google)
 * and the provider's body.
 */
export function classifyLLMError(error: string): LLMTestReason {
  const match = /^(?:[\w ]+ \()?(\d{3})\b/.exec(error) ?? /"code":\s*(\d{3})\b/.exec(error);
  const status = match ? Number(match[1]) : 0;

  if (
    status === 402 ||
    /insufficient_quota|insufficient (credit|balance|fund)|credit balance is too low|exceeded your current quota|key limit exceeded/i.test(error)
  ) {
    return "no_credit";
  }
  if (
    status === 401 ||
    /invalid.?api.?key|incorrect api key|api key (not valid|expired)|invalid x-api-key|authentication_error/i.test(error)
  ) {
    return "invalid_key";
  }
  if (
    (status === 404 && /\bmodels?\b/i.test(error)) ||
    /model_not_found|not a valid model|(unknown|invalid) model\b|\bmodel\b.{0,200}(does not exist|not found)/i.test(error)
  ) {
    return "unknown_model";
  }
  if (status === 403) return "access_denied";
  if (status === 404) return "not_found";
  if (status === 429) return "rate_limited";
  if (status === 0) {
    if (/connection error|connect timeout|fetch failed|ECONN|ENOTFOUND|EAI_AGAIN|EHOSTUNREACH|ENETUNREACH|certificate/i.test(error)) {
      return "unreachable";
    }
    if (/timed? ?out/i.test(error)) return "timeout";
  }
  return "provider_error";
}

function failure(
  reason: LLMTestReason,
  settings: LLMSettings,
  error: string,
  timeoutMs: number,
): LLMTestResult {
  // Providers can echo the key. Remove it before the text is shortened, or a
  // cut key would no longer match.
  const key = settings.api_key.trim();
  const redact = (text: string) => (key ? text.split(key).join("[REDACTED]") : text);
  const detail = shortError(redact(error), 300);
  const messages: Record<LLMTestReason, string> = {
    // No provider text here: it is the one that quotes the key, often in part.
    invalid_key: "The provider rejected the API key. Check that it is complete, not revoked, and belongs to this provider.",
    no_credit: "The provider accepted the key, but the account has no credit or quota left. Check the billing page of the provider.",
    unknown_model: `The provider does not know the model "${redact(settings.model)}", or this key has no access to it.`,
    access_denied: `The provider refused access (403). The key may lack a permission, or a proxy or firewall blocks the request. Answer: ${detail}`,
    not_found: `The address answered "not found" (404). Check the base URL; it often ends in /v1. Answer: ${detail}`,
    rate_limited: `The provider limits the request rate (429). Try again in a minute. Answer: ${detail}`,
    unreachable: `The provider's address could not be reached. Check the base URL, DNS, firewall and proxy settings. Error: ${detail}`,
    timeout: `No complete answer within ${Math.round(timeoutMs / 1000)} seconds. Check the base URL and proxy settings, and that the model is not overloaded or still loading.`,
    provider_error: `The request failed: ${detail}`,
  };
  return { ok: false, reason, message: messages[reason] };
}
