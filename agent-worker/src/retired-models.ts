/**
 * Saved model ids that left pi's catalog but keep a full spec in the worker.
 * Shared by `resolveModel()` and the generated model catalog (`retired`).
 */
import type { Model, ModelThinkingLevel } from "@earendil-works/pi-ai";

// Before RETIRED_CATALOG_MODELS: retiredOpenRouter() reads it at module load.
const ALL_THINKING_LEVELS: ModelThinkingLevel[] = ["off", "minimal", "low", "medium", "high", "xhigh", "max"];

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
  // Removed from the OpenRouter and NVIDIA catalogs in pi 1.12.0. The model
  // picker lists every catalog id, so any of them can be saved. Values are
  // the ones pi 1.9.1's catalog had (the committed model_catalog.json):
  // effort levels, image input, limits, prices; cache prices from pi-ai 1.9.1.
  "openrouter/inclusionai/ling-3.0-flash": retiredOpenRouter(262144, 32768, 0.021, 0.063, 0.0042),
  "openrouter/inclusionai/ling-3.0-flash-vl": retiredOpenRouter(131072, 32768, 0.06, 0.18, 0.012, { image: true }),
  "openrouter/meta/muse-ember-1.1:free": retiredOpenRouter(1048576, 524288, 0, 0, 0, { image: true, levels: ["minimal", "low", "medium", "high", "xhigh", "max"] }),
  "openrouter/meta/muse-spark-1.2-contributor": retiredOpenRouter(1048576, 943718, 0.1, 0.2, 0.002, { image: true, levels: ["minimal", "low", "medium", "high", "xhigh"] }),
  "openrouter/meta/muse-spark-1.3-contributor": retiredOpenRouter(1048576, 943718, 0.1, 0.2, 0.002, { image: true, levels: ["minimal", "low", "medium", "high", "xhigh", "max"] }),
  "openrouter/nvidia/nemotron-3-nano-30b-a3b": retiredOpenRouter(262144, 235929, 0.06, 0.24, 0.012),
  "openrouter/openai/gpt-5-mini:batch": retiredOpenRouter(400000, 128000, 0.125, 1, 0.0125, { image: true, levels: ["minimal", "low", "medium", "high"] }),
  "openrouter/openai/gpt-5-nano:batch": retiredOpenRouter(400000, 128000, 0.025, 0.2, 0.0025, { image: true, levels: ["minimal", "low", "medium", "high"] }),
  "openrouter/openai/gpt-5-pro": retiredOpenRouter(400000, 128000, 15, 120, 0, { image: true, levels: ["high"] }),
  "openrouter/openai/gpt-5-pro:batch": retiredOpenRouter(400000, 128000, 7.5, 60, 0, { image: true, levels: ["high"] }),
  "openrouter/openai/gpt-5:batch": retiredOpenRouter(400000, 128000, 0.625, 5, 0.0625, { image: true, levels: ["minimal", "low", "medium", "high"] }),
  "openrouter/openai/o3": retiredOpenRouter(200000, 100000, 2, 8, 0.5, { image: true, levels: ["minimal", "low", "medium", "high"] }),
  "openrouter/openai/o3-pro": retiredOpenRouter(200000, 100000, 20, 80, 0, { image: true, levels: ["minimal", "low", "medium", "high"] }),
  "openrouter/openai/o3:batch": retiredOpenRouter(200000, 100000, 1, 4, 0, { image: true, levels: ["minimal", "low", "medium", "high"] }),
  "openrouter/tencent/hy3": retiredOpenRouter(262144, 128000, 0.0825, 0.33, 0.020625, { levels: ["off", "low", "high"] }),
  "openrouter/thinkingmachines/inkling-small": retiredOpenRouter(524288, 262144, 0.45, 1.2, 0.1, { image: true, levels: ["off", "minimal", "low", "medium", "high", "max"] }),
  "openrouter/z-ai/glm-4.5": retiredOpenRouter(131072, 98304, 0.6, 2.2, 0.11),
  "openrouter/z-ai/glm-4.5v": retiredOpenRouter(65536, 16384, 0.6, 1.8, 0.11, { image: true }),
  "openrouter/z-ai/glm-5-turbo": retiredOpenRouter(202752, 131072, 1.2, 4, 0.24),
  "openrouter/~google/gemini-hydrogen-latest": retiredOpenRouter(1048576, 943718, 1.5, 7.5, 0.075, { image: true, cacheWrite: 0.083333, levels: ["low", "medium", "high", "xhigh"] }),
  "nvidia/mistralai/mistral-large-4-1t-a52b": {
    reasoning: true,
    input: ["text", "image"],
    contextWindow: 262_144,
    maxTokens: 262_144,
    // What every NVIDIA catalog model in pi 1.12.0 sets.
    headers: { "NVCF-POLL-SECONDS": "3600" },
    compat: {
      supportsStore: false,
      supportsReasoningEffort: false,
      maxTokensField: "max_tokens",
      supportsLongCacheRetention: false,
      supportsStrictMode: false,
    },
  } as Partial<Model<any>>,
};

/**
 * A retired OpenRouter model. `levels` = the efforts pi's catalog listed when
 * they differ from a map-less spec (off…high): each listed level maps to its
 * own name ("off" to "none", as pi's OpenRouter models do), the rest to null,
 * so pi never sends an effort the model rejects. Prices (incl. cache read /
 * write, which the committed catalog does not record) are pi-ai 1.9.1's.
 */
function retiredOpenRouter(
  contextWindow: number,
  maxTokens: number,
  input: number,
  output: number,
  cacheRead: number,
  opts: { image?: boolean; cacheWrite?: number; levels?: ModelThinkingLevel[] } = {},
): Partial<Model<any>> {
  const levels = opts.levels;
  return {
    reasoning: true,
    input: opts.image ? ["text", "image"] : ["text"],
    cost: { input, output, cacheRead, cacheWrite: opts.cacheWrite ?? 0 },
    contextWindow,
    maxTokens,
    ...(levels
      ? {
          thinkingLevelMap: Object.fromEntries(
            ALL_THINKING_LEVELS.map((l) => [l, levels.includes(l) ? (l === "off" ? "none" : l) : null]),
          ),
        }
      : {}),
    compat: { thinkingFormat: "openrouter", supportsStrictMode: true, sendSessionAffinityHeaders: true },
  } as Partial<Model<any>>;
}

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
