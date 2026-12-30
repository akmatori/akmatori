/**
 * Saved model ids that left pi's catalog but keep a full spec in the worker.
 * Shared by `resolveModel()` and the generated model catalog (`retired`).
 */
import type { Model } from "@earendil-works/pi-ai";

/**
 * Models that pi 1.5–1.12 removed from its catalog, but that saved Akmatori
 * configurations can still use. A plain synthesized spec turns reasoning on
 * and uses a 16k output limit, which changes their requests (o4-mini gets
 * effort levels it rejects, Ling 2.6 gets a `thinking` field, Nemotron 70B
 * gets twice its output limit). These are pi-ai 1.4.0's catalog values.
 */
const RETIRED_CLAUDE_SONNET_4_5: Partial<Model<any>> = {
  reasoning: true,
  input: ["text", "image"],
  cost: { input: 3, output: 15, cacheRead: 0.3, cacheWrite: 3.75 },
  contextWindow: 200_000,
  maxTokens: 64_000,
  promptCache: { short: 300, long: 3600 },
  compat: { supportsStrictTools: true },
};

export const RETIRED_CATALOG_MODELS: Record<string, Partial<Model<any>>> = {
  "openai/o4-mini": {
    reasoning: true,
    contextWindow: 200_000,
    maxTokens: 100_000,
    thinkingLevelMap: { off: null, minimal: null, low: "low", medium: "medium", high: "high", xhigh: null, max: null },
  },
  "nvidia/nvidia/llama-3.1-nemotron-70b-instruct": { reasoning: false, contextWindow: 128_000, maxTokens: 8192 },
  "ant-ling/Ling-2.6-1T": { reasoning: false, contextWindow: 262_144, maxTokens: 65_536 },
  "ant-ling/Ling-2.6-flash": { reasoning: false, contextWindow: 262_144, maxTokens: 65_536 },
  // Removed in pi 1.8–1.9; pi-ai 1.7.0's catalog values.
  "anthropic/claude-sonnet-4-5": RETIRED_CLAUDE_SONNET_4_5,
  "anthropic/claude-sonnet-4-5-20250929": RETIRED_CLAUDE_SONNET_4_5,
  "openrouter/google/gemini-2.5-pro": {
    reasoning: true,
    input: ["text", "image"],
    cost: {
      input: 1.25,
      output: 10,
      cacheRead: 0.125,
      cacheWrite: 0.375,
      tiers: [{ inputTokensAbove: 200_000, input: 2.5, output: 15, cacheRead: 0.25, cacheWrite: 0.375 }],
    },
    contextWindow: 1_048_576,
    maxTokens: 65_536,
    thinkingLevelMap: { off: null },
    compat: { thinkingFormat: "openrouter", supportsStrictMode: true, sendSessionAffinityHeaders: true },
  } as Partial<Model<any>>,
  // Removed from OpenAI's catalog in pi 1.12.0 (all were in the picker);
  // pi-ai 1.9.1's catalog values.
  "openai/gpt-5": retiredGpt5(1.25, 10, 0.125),
  "openai/gpt-5-mini": retiredGpt5(0.25, 2, 0.025),
  "openai/gpt-5-nano": retiredGpt5(0.05, 0.4, 0.005),
  "openai/gpt-5-pro": {
    ...retiredGpt5(15, 120, 0),
    // GPT-5 Pro accepts only high reasoning effort.
    thinkingLevelMap: { off: null, minimal: null, low: null, medium: null, high: "high", xhigh: null, max: null },
    compat: { supportsStrictMode: true },
  } as Partial<Model<any>>,
  "openai/o3": retiredO3(2, 8, 0.5),
  "openai/o3-pro": retiredO3(20, 80, 0),
};

function retiredGpt5(input: number, output: number, cacheRead: number): Partial<Model<any>> {
  return {
    reasoning: true,
    input: ["text", "image"],
    cost: { input, output, cacheRead, cacheWrite: 0 },
    contextWindow: 400_000,
    maxTokens: 128_000,
    thinkingLevelMap: { off: null, minimal: "minimal", low: "low", medium: "medium", high: "high", xhigh: null, max: null },
    compat: { supportsStrictMode: true, supportsOpenAIGrammarTools: true },
  } as Partial<Model<any>>;
}

function retiredO3(input: number, output: number, cacheRead: number): Partial<Model<any>> {
  return {
    reasoning: true,
    input: ["text", "image"],
    cost: { input, output, cacheRead, cacheWrite: 0 },
    contextWindow: 200_000,
    maxTokens: 100_000,
    thinkingLevelMap: { off: null, minimal: null, low: "low", medium: "medium", high: "high", xhigh: null, max: null },
    compat: { supportsStrictMode: true },
  } as Partial<Model<any>>;
}
