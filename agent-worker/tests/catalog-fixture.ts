// Base URLs and APIs of pi-ai's built-in catalog (1.4.0), one entry per
// provider and API. Test mocks of `getBuiltinModels()` return these so a
// synthesized model spec resolves the provider's real endpoint, as in prod.
const CATALOG: Record<string, Array<{ api: string; baseUrl: string }>> = {
  openai: [{ api: "openai-responses", baseUrl: "https://api.openai.com/v1" }],
  anthropic: [{ api: "anthropic-messages", baseUrl: "https://api.anthropic.com" }],
  google: [{ api: "google-generative-ai", baseUrl: "https://generativelanguage.googleapis.com/v1beta" }],
  openrouter: [
    { api: "anthropic-messages", baseUrl: "https://openrouter.ai/api" },
    { api: "openai-completions", baseUrl: "https://openrouter.ai/api/v1" },
  ],
  nvidia: [{ api: "openai-completions", baseUrl: "https://integrate.api.nvidia.com/v1" }],
  minimax: [{ api: "anthropic-messages", baseUrl: "https://api.minimax.io/anthropic" }],
  "ant-ling": [{ api: "openai-completions", baseUrl: "https://api.ant-ling.com/v1" }],
};

export function catalogModels(provider: string) {
  return (CATALOG[provider] ?? []).map((entry, i) => ({
    id: `${provider}-catalog-model-${i}`,
    name: `${provider} catalog model ${i}`,
    api: entry.api,
    provider,
    baseUrl: entry.baseUrl,
    reasoning: true,
    input: ["text"],
    cost: { input: 1, output: 1, cacheRead: 0, cacheWrite: 0 },
    contextWindow: 128000,
    maxTokens: 16384,
  }));
}
