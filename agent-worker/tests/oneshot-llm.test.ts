import { describe, it, expect, vi, beforeEach } from "vitest";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

// ---------------------------------------------------------------------------
// Mock pi-ai's `complete()` (compat entrypoint since 0.80.0) and
// `getBuiltinModel()` (providers/all). agent-runner.resolveModel() calls into
// getBuiltinModel(); we leave it to fall through to the custom model spec
// path so we don't need to mock the whole registry.
// ---------------------------------------------------------------------------

const completeMock = vi.fn();

vi.mock("@earendil-works/pi-ai/compat", () => ({
  complete: (...args: unknown[]) => completeMock(...args),
}));

vi.mock("@earendil-works/pi-ai/providers/all", async () => {
  const { catalogModels } = await import("./catalog-fixture.js");
  return {
    getBuiltinModel: vi.fn(() => undefined),
    getBuiltinModels: vi.fn((provider: string) =>
      provider === "openai-codex"
        ? [{
            id: "gpt-6.1-sol", name: "GPT-6.1 Sol", api: "openai-codex-responses", provider: "openai-codex",
            baseUrl: "https://chatgpt.com/backend-api", reasoning: true, input: ["text"],
            cost: { input: 1, output: 1, cacheRead: 0, cacheWrite: 0 }, contextWindow: 272000, maxTokens: 128000,
          }]
        : catalogModels(provider)),
  };
});

// Mock proxy.ts to avoid touching undici's real global dispatcher in tests.
const applyProxyConfigMock = vi.fn();
vi.mock("../src/proxy.js", () => ({
  applyProxyConfig: (...args: unknown[]) => applyProxyConfigMock(...args),
}));

import { getBuiltinModel } from "@earendil-works/pi-ai/providers/all";
import { runOneshotLLM, REASONING_HEADROOM_TOKENS } from "../src/oneshot-llm.js";
import type { LLMSettings, ProxyConfig } from "../src/types.js";

const validSettings: LLMSettings = {
  provider: "openai",
  api_key: "sk-test",
  model: "gpt-4o-mini",
  thinking_level: "medium",
};

function assistantText(text: string) {
  return {
    role: "assistant" as const,
    content: [{ type: "text" as const, text }],
    api: "openai-completions" as const,
    provider: "openai" as const,
    model: "gpt-4o-mini",
    usage: {
      input: 1,
      output: 1,
      cacheRead: 0,
      cacheWrite: 0,
      totalTokens: 2,
      cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 },
    },
    stopReason: "stop" as const,
    timestamp: Date.now(),
  };
}

beforeEach(() => {
  completeMock.mockReset();
  applyProxyConfigMock.mockReset();
});

describe("runOneshotLLM", () => {
  it("returns assistant text on happy path", async () => {
    completeMock.mockResolvedValue(assistantText("hello world"));

    const out = await runOneshotLLM({
      requestId: "req-1",
      user: "ping",
      llmSettings: validSettings,
    });
    expect(out).toBe("hello world");
    expect(completeMock).toHaveBeenCalledTimes(1);
  });

  it("sends a model missing from the catalog to its provider's endpoint, not OpenAI", async () => {
    completeMock.mockResolvedValue(assistantText("ok"));

    await runOneshotLLM({
      requestId: "req-antling",
      user: "ping",
      llmSettings: { provider: "ant-ling", api_key: "ling-key", model: "Ling-retired-1T" },
    });

    expect(completeMock.mock.calls[0][0].baseUrl).toBe("https://api.ant-ling.com/v1");
  });

  it("fails before any request when a custom provider has no base URL", async () => {
    await expect(
      runOneshotLLM({
        requestId: "req-custom-nourl",
        user: "ping",
        llmSettings: { provider: "custom", api_key: "k", model: "my-model" },
      }),
    ).rejects.toThrow(/No base URL for custom\/my-model/);
    expect(completeMock).not.toHaveBeenCalled();
  });

  it("propagates temperature and maxTokens to pi-ai complete()", async () => {
    completeMock.mockResolvedValue(assistantText("ok"));

    await runOneshotLLM({
      requestId: "req-2",
      user: "ping",
      maxTokens: 64,
      temperature: 0.42,
      llmSettings: validSettings,
    });

    const opts = completeMock.mock.calls[0][2];
    expect(opts.temperature).toBe(0.42);
    // The synthesized spec for an unknown model declares reasoning, so the
    // answer budget gets the reasoning headroom on top.
    expect(opts.maxTokens).toBe(64 + REASONING_HEADROOM_TOKENS);
    expect(opts.apiKey).toBe("sk-test");
    // Default 60s timeout when unset (above every Go caller's deadline)
    expect(opts.timeoutMs).toBe(60_000);
  });

  it("forwards systemPrompt when provided", async () => {
    completeMock.mockResolvedValue(assistantText("ok"));

    await runOneshotLLM({
      requestId: "req-3",
      system: "You are concise.",
      user: "summarize",
      llmSettings: validSettings,
    });

    const ctx = completeMock.mock.calls[0][1];
    expect(ctx.systemPrompt).toBe("You are concise.");
    expect(ctx.messages).toEqual([
      expect.objectContaining({ role: "user", content: "summarize" }),
    ]);
  });

  it("omits systemPrompt when not provided", async () => {
    completeMock.mockResolvedValue(assistantText("ok"));

    await runOneshotLLM({
      requestId: "req-3b",
      user: "summarize",
      llmSettings: validSettings,
    });

    const ctx = completeMock.mock.calls[0][1];
    expect(ctx.systemPrompt).toBeUndefined();
  });

  it("forwards AbortSignal to pi-ai complete()", async () => {
    completeMock.mockResolvedValue(assistantText("ok"));
    const ctrl = new AbortController();

    await runOneshotLLM({
      requestId: "req-4",
      user: "ping",
      llmSettings: validSettings,
      signal: ctrl.signal,
    });

    const opts = completeMock.mock.calls[0][2];
    expect(opts.signal).toBe(ctrl.signal);
  });

  it("applies proxy config before calling complete()", async () => {
    completeMock.mockResolvedValue(assistantText("ok"));
    const proxy: ProxyConfig = {
      url: "http://proxy:8080",
      no_proxy: "localhost",
      llm_enabled: true,
      slack_enabled: false,
      zabbix_enabled: false,
      victoria_metrics_enabled: false,
    };

    await runOneshotLLM({
      requestId: "req-5",
      user: "ping",
      llmSettings: validSettings,
      proxyConfig: proxy,
    });

    expect(applyProxyConfigMock).toHaveBeenCalledWith(proxy);
  });

  it("throws when assistant message stopReason is error", async () => {
    completeMock.mockResolvedValue({
      ...assistantText(""),
      stopReason: "error" as const,
      errorMessage: "rate limited",
    });

    await expect(
      runOneshotLLM({
        requestId: "req-6",
        user: "ping",
        llmSettings: validSettings,
      }),
    ).rejects.toThrow(/rate limited/);
  });

  it("retries once without temperature when the provider rejects it, then remembers the model", async () => {
    // Anthropic claude-sonnet-5 rejects the parameter outright; pi-ai 0.80.6's
    // catalog lacks supportsTemperature:false for it, so the 400 reaches us.
    // NOTE: the rejection cache is module-level, so this test uses a dedicated
    // model name to avoid leaking state into sibling tests.
    const sonnetSettings: LLMSettings = {
      ...validSettings,
      provider: "anthropic",
      model: "claude-sonnet-5",
    };
    completeMock
      .mockResolvedValueOnce({
        ...assistantText(""),
        stopReason: "error" as const,
        errorMessage: '400 {"type":"error","error":{"type":"invalid_request_error","message":"`temperature` is deprecated for this model."}}',
      })
      .mockResolvedValueOnce(assistantText("Nginx local request connection timeout on sg1-hw-edge1"));

    const out = await runOneshotLLM({
      requestId: "req-temp-retry",
      user: "ping",
      temperature: 0.3,
      llmSettings: sonnetSettings,
    });

    expect(out).toBe("Nginx local request connection timeout on sg1-hw-edge1");
    expect(completeMock).toHaveBeenCalledTimes(2);
    expect(completeMock.mock.calls[0][2].temperature).toBe(0.3);
    expect(completeMock.mock.calls[1][2].temperature).toBeUndefined();
    // Everything else is preserved on the retry.
    expect(completeMock.mock.calls[1][2].apiKey).toBe("sk-test");

    // Second call for the same model: skip temperature up front — one
    // request, no doomed probe.
    completeMock.mockClear();
    completeMock.mockResolvedValue(assistantText("second title"));
    const out2 = await runOneshotLLM({
      requestId: "req-temp-cached",
      user: "ping again",
      temperature: 0.3,
      llmSettings: sonnetSettings,
    });
    expect(out2).toBe("second title");
    expect(completeMock).toHaveBeenCalledTimes(1);
    expect(completeMock.mock.calls[0][2].temperature).toBeUndefined();
  });

  it("does not retry temperature-rejection when no temperature was sent", async () => {
    completeMock.mockResolvedValue({
      ...assistantText(""),
      stopReason: "error" as const,
      errorMessage: "`temperature` is deprecated for this model.",
    });

    await expect(
      runOneshotLLM({
        requestId: "req-temp-no-retry",
        user: "ping",
        llmSettings: validSettings,
      }),
    ).rejects.toThrow(/temperature/);
    expect(completeMock).toHaveBeenCalledTimes(1);
  });

  it("does not retry on unrelated provider errors", async () => {
    completeMock.mockResolvedValue({
      ...assistantText(""),
      stopReason: "error" as const,
      errorMessage: "overloaded",
    });

    await expect(
      runOneshotLLM({
        requestId: "req-no-retry",
        user: "ping",
        temperature: 0.3,
        llmSettings: validSettings,
      }),
    ).rejects.toThrow(/overloaded/);
    expect(completeMock).toHaveBeenCalledTimes(1);
  });

  it("retries a dropped connection up to two times", async () => {
    const dropped = {
      ...assistantText(""),
      stopReason: "error" as const,
      errorMessage: "terminated",
    };
    completeMock
      .mockResolvedValueOnce(dropped)
      .mockResolvedValueOnce(dropped)
      .mockResolvedValueOnce(assistantText("third time"));

    const out = await runOneshotLLM({
      requestId: "req-terminated",
      user: "ping",
      temperature: 0.3,
      llmSettings: validSettings,
    });

    expect(out).toBe("third time");
    expect(completeMock).toHaveBeenCalledTimes(3);
    // The retry is the same request.
    expect(completeMock.mock.calls[2][2].temperature).toBe(0.3);
  });

  it("gives up after two retries of a dropped connection", async () => {
    completeMock.mockResolvedValue({
      ...assistantText(""),
      stopReason: "error" as const,
      errorMessage: "terminated",
    });

    await expect(
      runOneshotLLM({
        requestId: "req-terminated-3",
        user: "ping",
        llmSettings: validSettings,
      }),
    ).rejects.toThrow(/terminated/);
    expect(completeMock).toHaveBeenCalledTimes(3);
  });

  it("does not retry a dropped connection after the caller aborted", async () => {
    completeMock.mockResolvedValue({
      ...assistantText(""),
      stopReason: "error" as const,
      errorMessage: "terminated",
    });
    const controller = new AbortController();
    controller.abort();

    await expect(
      runOneshotLLM({
        requestId: "req-terminated-aborted",
        user: "ping",
        llmSettings: validSettings,
        signal: controller.signal,
      }),
    ).rejects.toThrow(/terminated/);
    expect(completeMock).toHaveBeenCalledTimes(1);
  });

  it("throws when assistant message stopReason is aborted", async () => {
    completeMock.mockResolvedValue({
      ...assistantText(""),
      stopReason: "aborted" as const,
    });

    await expect(
      runOneshotLLM({
        requestId: "req-7",
        user: "ping",
        llmSettings: validSettings,
      }),
    ).rejects.toThrow(/aborted/);
  });

  // pi 0.83.0 added "pending", 0.84.0 added "deferred". Both mean the text is
  // not final; returning it as an answer would silently corrupt an incident
  // title or an alert extraction instead of falling back deterministically.
  it.each(["pending", "deferred"] as const)(
    "throws rather than returning a non-final %s response",
    async (stopReason) => {
      completeMock.mockResolvedValue({
        ...assistantText("half an ans"),
        stopReason,
      });

      await expect(
        runOneshotLLM({
          requestId: `req-${stopReason}`,
          user: "ping",
          llmSettings: validSettings,
        }),
      ).rejects.toThrow(new RegExp(stopReason));
    },
  );

  it("rejects when request_id missing", async () => {
    await expect(
      runOneshotLLM({
        requestId: "",
        user: "ping",
        llmSettings: validSettings,
      }),
    ).rejects.toThrow(/request_id/);
    expect(completeMock).not.toHaveBeenCalled();
  });

  it("rejects when user prompt missing", async () => {
    await expect(
      runOneshotLLM({
        requestId: "req-8",
        user: "",
        llmSettings: validSettings,
      }),
    ).rejects.toThrow(/user prompt/);
    expect(completeMock).not.toHaveBeenCalled();
  });

  it("rejects when LLM settings missing api_key", async () => {
    await expect(
      runOneshotLLM({
        requestId: "req-9",
        user: "ping",
        llmSettings: { ...validSettings, api_key: "" },
      }),
    ).rejects.toThrow(/API key/);
    expect(completeMock).not.toHaveBeenCalled();
  });

  it("trims whitespace and concatenates multiple text blocks", async () => {
    completeMock.mockResolvedValue({
      ...assistantText(""),
      content: [
        { type: "text" as const, text: "  hello " },
        { type: "thinking" as const, thinking: "internal reasoning" },
        { type: "text" as const, text: "world  " },
      ],
    });

    const out = await runOneshotLLM({
      requestId: "req-10",
      user: "ping",
      llmSettings: validSettings,
    });
    expect(out).toBe("hello world");
  });

  it("sends the caller's maxTokens unchanged for a non-reasoning model", async () => {
    vi.mocked(getBuiltinModel).mockReturnValueOnce({
      id: "gpt-4o-mini",
      name: "gpt-4o-mini",
      api: "openai-completions",
      provider: "openai",
      baseUrl: "https://api.openai.com/v1",
      reasoning: false,
      input: ["text"],
      cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
      contextWindow: 128000,
      maxTokens: 16384,
    } as unknown as ReturnType<typeof getBuiltinModel>);
    completeMock.mockResolvedValue(assistantText("ok"));

    await runOneshotLLM({
      requestId: "req-11",
      user: "ping",
      maxTokens: 64,
      llmSettings: validSettings,
    });

    expect(completeMock.mock.calls[0][2].maxTokens).toBe(64);
  });

  it("throws when the token limit is hit before any answer text", async () => {
    completeMock.mockResolvedValue({
      ...assistantText(""),
      content: [{ type: "thinking" as const, thinking: "still thinking..." }],
      stopReason: "length" as const,
    });

    await expect(
      runOneshotLLM({
        requestId: "req-12",
        user: "ping",
        maxTokens: 250,
        llmSettings: validSettings,
      }),
    ).rejects.toThrow(/token limit reached before any answer text/);
  });

  it("returns partial text cut by the token limit", async () => {
    completeMock.mockResolvedValue({
      ...assistantText("A long summary that was cut"),
      stopReason: "length" as const,
    });

    const out = await runOneshotLLM({
      requestId: "req-13",
      user: "ping",
      llmSettings: validSettings,
    });
    expect(out).toBe("A long summary that was cut");
  });
});

// ---------------------------------------------------------------------------
// Fallback LLM (issue #105)
// ---------------------------------------------------------------------------

describe("runOneshotWithFallback", () => {
  const primary: LLMSettings = {
    provider: "custom",
    api_key: "sk-primary",
    model: "deepseek-v4.1-flash",
    base_url: "https://llm.internal/v1",
    thinking_level: "medium",
  };
  const fallback: LLMSettings = {
    provider: "openai",
    api_key: "sk-fallback",
    model: "gpt-4o-mini",
    thinking_level: "medium",
    max_tokens: 300,
    temperature: 0,
  };
  const errorResult = (errorMessage: string) => ({
    ...assistantText(""),
    content: [],
    stopReason: "error" as const,
    errorMessage,
  });

  beforeEach(async () => {
    const { primaryBreaker } = await import("../src/llm-fallback.js");
    primaryBreaker.reset();
  });

  it("answers from the primary and reports it", async () => {
    const { runOneshotWithFallback } = await import("../src/oneshot-llm.js");
    completeMock.mockResolvedValue(assistantText("from primary"));
    const out = await runOneshotWithFallback({
      requestId: "r1",
      user: "classify",
      llmSettings: primary,
      fallbackLlmSettings: fallback,
    });
    expect(out.text).toBe("from primary");
    expect(out.used).toEqual({ llm_provider: "custom", llm_model: "deepseek-v4.1-flash", llm_thinking_level: "medium" });
    expect(completeMock).toHaveBeenCalledTimes(1);
  });

  it("uses the fallback after a 500 with the fallback's key and merged sampling", async () => {
    const { runOneshotWithFallback } = await import("../src/oneshot-llm.js");
    completeMock
      .mockResolvedValueOnce(errorResult("500 status code (no body)"))
      .mockResolvedValueOnce(assistantText("from fallback"));
    const out = await runOneshotWithFallback({
      requestId: "r2",
      user: "classify",
      maxTokens: 50,
      temperature: 0.3,
      llmSettings: primary,
      fallbackLlmSettings: fallback,
    });
    expect(out.text).toBe("from fallback");
    expect(out.used.llm_model).toBe("gpt-4o-mini");
    expect(out.used.llm_fallback_from).toBe("custom/deepseek-v4.1-flash");
    expect(out.used.llm_fallback_reason).toBe("500 status code (no body)");
    const [model, , options] = completeMock.mock.calls[1];
    expect(model.id).toBe("gpt-4o-mini");
    expect(options.apiKey).toBe("sk-fallback");
    expect(options.maxTokens).toBe(300 + REASONING_HEADROOM_TOKENS); // synthesized spec = reasoning model
    expect(options.temperature).toBe(0);
  });

  // pi 1.9.0 flags only MALFORMED_RESPONSE; an OpenRouter upstream failure
  // that arrives as an empty `stop` must not return "" as a success.
  it("uses the fallback when the primary returns an empty stop with a failure native reason", async () => {
    const { runOneshotWithFallback } = await import("../src/oneshot-llm.js");
    completeMock
      .mockResolvedValueOnce({
        ...assistantText(""),
        content: [{ type: "thinking", thinking: "Let me think" }],
        stopReason: "stop" as const,
        rawStopReason: "stop.insufficient_system_resource",
      })
      .mockResolvedValueOnce(assistantText("from fallback"));
    const out = await runOneshotWithFallback({
      requestId: "r-empty",
      user: "classify",
      llmSettings: primary,
      fallbackLlmSettings: fallback,
    });
    expect(out.text).toBe("from fallback");
    expect(out.used.llm_fallback_reason).toBe(
      "OpenRouter returned an empty response (native_finish_reason: insufficient_system_resource)",
    );
  });

  it("keeps a clean empty end_turn as an empty answer", async () => {
    const { runOneshotWithFallback } = await import("../src/oneshot-llm.js");
    completeMock.mockResolvedValueOnce({
      ...assistantText(""),
      content: [],
      stopReason: "stop" as const,
      rawStopReason: "stop.end_turn",
    });
    const out = await runOneshotWithFallback({
      requestId: "r-end-turn",
      user: "classify",
      llmSettings: primary,
      fallbackLlmSettings: fallback,
    });
    expect(out.text).toBe("");
    expect(completeMock).toHaveBeenCalledTimes(1);
  });

  it("uses the fallback when the Codex primary has no usable sign-in", async () => {
    const { runOneshotWithFallback } = await import("../src/oneshot-llm.js");
    // An empty agent dir: no stored ChatGPT sign-in.
    const agentDir = await mkdtemp(join(tmpdir(), "akmatori-codex-oneshot-"));
    vi.stubEnv("PI_CODING_AGENT_DIR", agentDir);
    try {
      const codex: LLMSettings = { provider: "openai-codex", api_key: "", model: "gpt-6.1-sol", thinking_level: "medium" };
      completeMock.mockResolvedValueOnce(assistantText("from fallback"));
      const out = await runOneshotWithFallback({
        requestId: "r-codex",
        user: "classify",
        llmSettings: codex,
        fallbackLlmSettings: fallback,
      });
      expect(out.text).toBe("from fallback");
      expect(out.used.llm_fallback_from).toBe("openai-codex/gpt-6.1-sol");
      expect(out.used.llm_fallback_reason).toContain("Connect ChatGPT");
      expect(completeMock).toHaveBeenCalledTimes(1);
      expect(completeMock.mock.calls[0][2].apiKey).toBe("sk-fallback");
    } finally {
      vi.unstubAllEnvs();
      await rm(agentDir, { recursive: true, force: true });
    }
  });

  it("does not fall back when the primary has no base URL, even if its model id looks like a 5xx", async () => {
    const { runOneshotWithFallback } = await import("../src/oneshot-llm.js");
    const noUrl: LLMSettings = { provider: "custom", api_key: "k", model: "model-503", thinking_level: "medium" };
    await expect(
      runOneshotWithFallback({ requestId: "r-nourl", user: "x", llmSettings: noUrl, fallbackLlmSettings: fallback }),
    ).rejects.toThrow(/No base URL for custom\/model-503/);
    expect(completeMock).not.toHaveBeenCalled();
  });

  it("does not fall back on a non-transient error", async () => {
    const { runOneshotWithFallback } = await import("../src/oneshot-llm.js");
    completeMock.mockResolvedValue(errorResult("401 Incorrect API key provided"));
    await expect(
      runOneshotWithFallback({ requestId: "r3", user: "x", llmSettings: primary, fallbackLlmSettings: fallback }),
    ).rejects.toThrow("401 Incorrect API key provided");
    expect(completeMock).toHaveBeenCalledTimes(1);
  });

  it("without a fallback config behaves like runOneshotLLM", async () => {
    const { runOneshotWithFallback } = await import("../src/oneshot-llm.js");
    completeMock.mockResolvedValue(errorResult("500 status code (no body)"));
    await expect(
      runOneshotWithFallback({ requestId: "r4", user: "x", llmSettings: primary }),
    ).rejects.toThrow("500 status code (no body)");
    expect(completeMock).toHaveBeenCalledTimes(1);
  });

  it("without a fallback config ends a call that stalls after 60 s", async () => {
    const { runOneshotWithFallback } = await import("../src/oneshot-llm.js");
    // Stalled after the headers: only the abort signal ends it.
    completeMock.mockImplementation(async (_model: unknown, _ctx: unknown, opts: { signal?: AbortSignal }) => {
      await new Promise<void>((resolve) => opts.signal?.addEventListener("abort", () => resolve()));
      return { ...assistantText(""), content: [], stopReason: "aborted" as const };
    });
    vi.useFakeTimers();
    try {
      let outcome = "still waiting";
      runOneshotWithFallback({ requestId: "r-stall", user: "x", llmSettings: primary }).then(
        () => (outcome = "answered"),
        (err: Error) => (outcome = err.message),
      );
      await vi.advanceTimersByTimeAsync(59_000);
      expect(outcome).toBe("still waiting");
      await vi.advanceTimersByTimeAsync(1_000);
      expect(outcome).toBe("oneshot_llm: request timed out (time budget used up)");
    } finally {
      vi.useRealTimers();
    }
  });

  it("gives the primary 60% of the caller's wait and the fallback the rest", async () => {
    const { runOneshotWithFallback } = await import("../src/oneshot-llm.js");
    completeMock
      .mockResolvedValueOnce(errorResult("Request timed out."))
      .mockResolvedValueOnce(assistantText("fb"));
    await runOneshotWithFallback({
      requestId: "r6",
      user: "x",
      llmSettings: primary,
      fallbackLlmSettings: fallback,
      budgetMs: 30_000,
    });
    expect(completeMock.mock.calls[0][2].timeoutMs).toBe(18_000);
    const fallbackTimeout = completeMock.mock.calls[1][2].timeoutMs;
    expect(fallbackTimeout).toBeGreaterThan(25_000);
    expect(fallbackTimeout).toBeLessThanOrEqual(30_000);
  });

  it("caps the primary's connection retries by its share of the budget", async () => {
    const { runOneshotWithFallback } = await import("../src/oneshot-llm.js");
    // Each primary request takes 1.5 s and fails with a retryable connection
    // error. Budget 8 s → primary share 4.8 s: request 1 (0-1.5 s), delay,
    // request 2 (2.0-3.5 s); a third would not fit, so the fallback starts at
    // ~3.5 s with ~4.5 s left. Without the cap all 3 requests would run.
    completeMock.mockImplementation(async (model: { id: string }) => {
      if (model.id === "gpt-4o-mini") return assistantText("fb");
      await new Promise((r) => setTimeout(r, 1_500));
      return errorResult("terminated");
    });
    const out = await runOneshotWithFallback({
      requestId: "r8",
      user: "x",
      llmSettings: primary,
      fallbackLlmSettings: fallback,
      budgetMs: 8_000,
    });
    expect(out.text).toBe("fb");
    const primaryCalls = completeMock.mock.calls.filter(([m]) => (m as { id: string }).id !== "gpt-4o-mini");
    expect(primaryCalls).toHaveLength(2);
    expect((primaryCalls[1][2] as { timeoutMs: number }).timeoutMs).toBeLessThanOrEqual(2_800);
    const [, , fbOpts] = completeMock.mock.calls.at(-1)!;
    expect((fbOpts as { timeoutMs: number }).timeoutMs).toBeGreaterThan(3_000);
  }, 15_000);

  it("aborts a primary stream that stalls and still answers from the fallback", async () => {
    const { runOneshotWithFallback } = await import("../src/oneshot-llm.js");
    // The primary never resolves on its own (stream stalled after headers);
    // only the abort signal ends it, as pi-ai does with stopReason "aborted".
    completeMock.mockImplementation(async (model: { id: string }, _ctx: unknown, opts: { signal?: AbortSignal }) => {
      if (model.id === "gpt-4o-mini") return assistantText("fb");
      await new Promise<void>((resolve) => opts.signal?.addEventListener("abort", () => resolve()));
      return { ...assistantText(""), content: [], stopReason: "aborted" as const };
    });
    const out = await runOneshotWithFallback({
      requestId: "r9",
      user: "x",
      llmSettings: primary,
      fallbackLlmSettings: fallback,
      budgetMs: 8_000,
    });
    expect(out.text).toBe("fb");
    expect(out.used.llm_fallback_reason).toContain("timed out");
  }, 15_000);

  it("does not start a fallback the caller cannot wait for", async () => {
    const { runOneshotWithFallback } = await import("../src/oneshot-llm.js");
    completeMock.mockImplementationOnce(async () => {
      await new Promise((r) => setTimeout(r, 30));
      return errorResult("500 status code (no body)");
    });
    await expect(
      runOneshotWithFallback({
        requestId: "r7",
        user: "x",
        llmSettings: primary,
        fallbackLlmSettings: fallback,
        budgetMs: 1_000,
      }),
    ).rejects.toThrow("500 status code (no body)");
    expect(completeMock).toHaveBeenCalledTimes(1);
  });

  it("goes straight to the fallback while the breaker is open", async () => {
    const { runOneshotWithFallback } = await import("../src/oneshot-llm.js");
    const { FAILURE_THRESHOLD } = await import("../src/llm-fallback.js");
    completeMock.mockImplementation(async (model: { id: string }) =>
      model.id === "gpt-4o-mini" ? assistantText("fb") : errorResult("503 Service Unavailable"),
    );
    for (let i = 0; i < FAILURE_THRESHOLD; i++) {
      await runOneshotWithFallback({ requestId: `w${i}`, user: "x", llmSettings: primary, fallbackLlmSettings: fallback });
    }
    completeMock.mockClear();
    const out = await runOneshotWithFallback({
      requestId: "r5",
      user: "x",
      llmSettings: primary,
      fallbackLlmSettings: fallback,
    });
    expect(out.text).toBe("fb");
    expect(out.used.llm_fallback_reason).toBe("primary skipped: circuit breaker open");
    expect(completeMock).toHaveBeenCalledTimes(1);
  });
});
