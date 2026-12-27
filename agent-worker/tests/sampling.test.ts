import { describe, it, expect, vi } from "vitest";
import { getBuiltinModel } from "@earendil-works/pi-ai/providers/all";
import {
  applySamplingToPayload,
  createSamplingPayloadHook,
  hasSamplingParams,
  pickSamplingParams,
} from "../src/sampling.js";

describe("pickSamplingParams", () => {
  it("returns undefined when nothing is configured", () => {
    expect(pickSamplingParams(undefined)).toBeUndefined();
    expect(pickSamplingParams({})).toBeUndefined();
  });

  it("keeps 0 — a real setting, not an absent one", () => {
    expect(pickSamplingParams({ temperature: 0 })).toEqual({ temperature: 0 });
    expect(hasSamplingParams({ temperature: 0 })).toBe(true);
  });

  it("ignores non-numeric wire values", () => {
    expect(pickSamplingParams({ temperature: "0.5" as unknown as number })).toBeUndefined();
  });
});

describe("applySamplingToPayload", () => {
  it("leaves the payload untouched when nothing is configured", () => {
    const payload = { model: "m", messages: [] };
    const { payload: next, drops } = applySamplingToPayload(payload, undefined, {
      api: "anthropic-messages",
    });
    expect(next).toBeUndefined();
    expect(drops).toEqual([]);
  });

  it("does not mutate the payload it was given", () => {
    const payload = { model: "m", max_tokens: 4096 };
    applySamplingToPayload(payload, { temperature: 0.3 }, { api: "anthropic-messages" });
    expect(payload).toEqual({ model: "m", max_tokens: 4096 });
  });

  describe("anthropic-messages", () => {
    it("maps all four parameters onto the top level", () => {
      const { payload } = applySamplingToPayload(
        { model: "claude-sonnet-5", max_tokens: 4096 },
        { temperature: 0.2, top_p: 0.9, top_k: 40, max_tokens: 8192 },
        { api: "anthropic-messages", provider: "anthropic" },
      );
      expect(payload).toMatchObject({
        temperature: 0.2,
        top_p: 0.9,
        top_k: 40,
        max_tokens: 8192,
      });
    });

    it("drops temperature/top_p/top_k when extended thinking is on, keeping max_tokens", () => {
      const { payload, drops } = applySamplingToPayload(
        { model: "claude-sonnet-5", max_tokens: 4096, thinking: { type: "enabled", budget_tokens: 2000 } },
        { temperature: 0.2, top_p: 0.9, top_k: 40, max_tokens: 8192 },
        { api: "anthropic-messages", provider: "anthropic" },
      );
      expect(payload).toMatchObject({ max_tokens: 8192 });
      expect(payload).not.toHaveProperty("temperature");
      expect(payload).not.toHaveProperty("top_p");
      expect(payload).not.toHaveProperty("top_k");
      expect(drops.map((d) => d.param).sort()).toEqual(["temperature", "top_k", "top_p"]);
    });

    describe("models that reject temperature", () => {
      const thinkingModes: Array<[string, Record<string, unknown>]> = [
        ["adaptive thinking", { thinking: { type: "adaptive" } }],
        ["thinking disabled", { thinking: { type: "disabled" } }],
        ["no thinking field", {}],
      ];
      const compats: Array<[string, Record<string, boolean>]> = [
        ["supportsTemperature: false", { supportsTemperature: false }],
        ["supportsMidConvoEffort: true", { supportsMidConvoEffort: true }],
      ];
      for (const [compatName, compat] of compats) {
        for (const [modeName, extra] of thinkingModes) {
          it(`drops temperature with ${compatName} and ${modeName}, keeping top_p/top_k/max_tokens`, () => {
            const { payload, drops } = applySamplingToPayload(
              { model: "claude-opus-4-7", max_tokens: 4096, ...extra },
              { temperature: 0.2, top_p: 0.9, top_k: 40, max_tokens: 8192 },
              { api: "anthropic-messages", provider: "anthropic", compat },
            );
            expect(payload).not.toHaveProperty("temperature");
            expect(payload).toMatchObject({ top_p: 0.9, top_k: 40, max_tokens: 8192 });
            expect(drops).toEqual([
              { param: "temperature", reason: "this Claude model does not accept temperature" },
            ]);
          });
        }
      }

      it("keeps temperature for forceAdaptiveThinking specs (MiniMax, compatible endpoints)", () => {
        const { payload, drops } = applySamplingToPayload(
          { model: "MiniMax-M3", max_tokens: 4096, thinking: { type: "adaptive" } },
          { temperature: 0.2 },
          { api: "anthropic-messages", provider: "minimax", compat: { forceAdaptiveThinking: true } as never },
        );
        expect(payload).toMatchObject({ temperature: 0.2 });
        expect(drops).toEqual([]);
      });

      it("keeps temperature when supportsTemperature is true", () => {
        const { payload } = applySamplingToPayload(
          { model: "claude-sonnet-4-6", max_tokens: 4096 },
          { temperature: 0.2 },
          { api: "anthropic-messages", provider: "anthropic", compat: { supportsTemperature: true } },
        );
        expect(payload).toMatchObject({ temperature: 0.2 });
      });
    });
  });

  describe("openai-completions", () => {
    it("reuses whichever output-length field the payload already carries", () => {
      const withLegacy = applySamplingToPayload(
        { model: "m", max_tokens: 100 },
        { max_tokens: 900 },
        { api: "openai-completions", provider: "nvidia" },
      );
      expect(withLegacy.payload).toMatchObject({ max_tokens: 900 });
      expect(withLegacy.payload).not.toHaveProperty("max_completion_tokens");

      const withModern = applySamplingToPayload(
        { model: "m", max_completion_tokens: 100 },
        { max_tokens: 900 },
        { api: "openai-completions", provider: "custom" },
      );
      expect(withModern.payload).toMatchObject({ max_completion_tokens: 900 });
      expect(withModern.payload).not.toHaveProperty("max_tokens");
    });

    it("falls back to the compat field when the payload carries neither", () => {
      const antLing = applySamplingToPayload(
        { model: "m" },
        { max_tokens: 900 },
        { api: "openai-completions", provider: "ant-ling", compat: { maxTokensField: "max_tokens" } },
      );
      expect(antLing.payload).toMatchObject({ max_tokens: 900 });

      const openrouter = applySamplingToPayload(
        { model: "m" },
        { max_tokens: 900 },
        { api: "openai-completions", provider: "openrouter" },
      );
      expect(openrouter.payload).toMatchObject({ max_completion_tokens: 900 });
    });

    it("sends top_k to compatible gateways but not to OpenAI itself", () => {
      const nim = applySamplingToPayload(
        { model: "m" },
        { top_k: 40 },
        { api: "openai-completions", provider: "nvidia" },
      );
      expect(nim.payload).toMatchObject({ top_k: 40 });

      const openai = applySamplingToPayload(
        { model: "m" },
        { top_k: 40 },
        { api: "openai-completions", provider: "openai", baseUrl: "https://api.openai.com/v1" },
      );
      expect(openai.payload).toBeUndefined();
      expect(openai.drops).toHaveLength(1);
      expect(openai.drops[0].param).toBe("top_k");
    });
  });

  describe("openai-responses", () => {
    it("uses max_output_tokens and refuses top_k", () => {
      const { payload, drops } = applySamplingToPayload(
        { model: "gpt-5.5", input: [] },
        { temperature: 0.4, top_p: 0.8, top_k: 40, max_tokens: 2048 },
        { api: "openai-responses", provider: "openai" },
      );
      expect(payload).toMatchObject({
        temperature: 0.4,
        top_p: 0.8,
        max_output_tokens: 2048,
      });
      expect(drops.map((d) => d.param)).toEqual(["top_k"]);
    });

    it("skips sampling controls while reasoning is enabled", () => {
      const { payload, drops } = applySamplingToPayload(
        { model: "gpt-5.5", input: [], reasoning: { effort: "medium" } },
        { temperature: 0.4, max_tokens: 2048 },
        { api: "openai-responses", provider: "openai" },
      );
      expect(payload).toMatchObject({ max_output_tokens: 2048 });
      expect(payload).not.toHaveProperty("temperature");
      expect(drops.map((d) => d.param)).toContain("temperature");
    });
  });

  describe("google-generative-ai", () => {
    it("nests camelCase settings under config without clobbering it", () => {
      const { payload } = applySamplingToPayload(
        { model: "gemini-3-pro", contents: [], config: { systemInstruction: "hi", temperature: 1 } },
        { temperature: 0.2, top_p: 0.9, top_k: 40, max_tokens: 8192 },
        { api: "google-generative-ai", provider: "google" },
      );
      expect(payload).toMatchObject({
        config: {
          systemInstruction: "hi",
          temperature: 0.2,
          topP: 0.9,
          topK: 40,
          maxOutputTokens: 8192,
        },
      });
    });
  });

  describe("bedrock-converse-stream", () => {
    it("splits between inferenceConfig and additionalModelRequestFields", () => {
      const { payload } = applySamplingToPayload(
        { modelId: "m", inferenceConfig: { maxTokens: 4096 } },
        { temperature: 0.2, top_p: 0.9, top_k: 40, max_tokens: 8192 },
        { api: "bedrock-converse-stream", provider: "bedrock" },
      );
      expect(payload).toMatchObject({
        inferenceConfig: { temperature: 0.2, topP: 0.9, maxTokens: 8192 },
        additionalModelRequestFields: { top_k: 40 },
      });
    });
  });

  // pi lowers the output limit below the model default for a prompt-cache warm
  // (1 token) and for a nearly full context window. The operator's max_tokens
  // must not raise it again.
  describe("max_tokens below the model default is a ceiling", () => {
    const params = { temperature: 0.2, max_tokens: 8192 };
    const model = { provider: "x", maxTokens: 64_000 };
    it.each([
      ["anthropic-messages", { max_tokens: 1 }, (p: any) => p.max_tokens],
      ["openai-completions", { max_completion_tokens: 1 }, (p: any) => p.max_completion_tokens],
      ["openai-completions", { max_tokens: 1 }, (p: any) => p.max_tokens],
      ["openai-responses", { max_output_tokens: 1 }, (p: any) => p.max_output_tokens],
      ["google-generative-ai", { config: { maxOutputTokens: 1 } }, (p: any) => p.config.maxOutputTokens],
      ["bedrock-converse-stream", { inferenceConfig: { maxTokens: 1 } }, (p: any) => p.inferenceConfig.maxTokens],
      ["mistral-conversations", { maxTokens: 1 }, (p: any) => p.maxTokens],
    ])("cache warm keeps 1 token: %s %j", (api, warm, limit) => {
      const { payload } = applySamplingToPayload({ model: "m", ...warm }, params, { api, ...model });
      expect(limit(payload)).toBe(1);
    });

    it("keeps pi's context-window clamp", () => {
      const { payload } = applySamplingToPayload({ model: "m", max_tokens: 1004 }, params, {
        api: "anthropic-messages",
        ...model,
      });
      expect((payload as any).max_tokens).toBe(1004);
    });

    it("lets the operator lower a clamped limit", () => {
      const { payload } = applySamplingToPayload({ model: "m", max_tokens: 20_000 }, params, {
        api: "anthropic-messages",
        ...model,
      });
      expect((payload as any).max_tokens).toBe(8192);
    });

    it("applies the operator value when pi sent the model default", () => {
      const { payload } = applySamplingToPayload({ model: "m", max_tokens: 4096 }, { max_tokens: 32_000 }, {
        api: "anthropic-messages",
        provider: "x",
        maxTokens: 4096,
      });
      expect((payload as any).max_tokens).toBe(32_000);
    });

    it("applies the operator value when the model default is unknown", () => {
      const { payload } = applySamplingToPayload({ model: "m", max_tokens: 4096 }, params, { api: "anthropic-messages" });
      expect((payload as any).max_tokens).toBe(8192);
    });
  });

  it("reports every parameter as dropped for an unmapped API", () => {
    const { payload, drops } = applySamplingToPayload(
      { anything: true },
      { temperature: 0.2, top_k: 5 },
      { api: "some-future-api" },
    );
    expect(payload).toBeUndefined();
    expect(drops.map((d) => d.param).sort()).toEqual(["temperature", "top_k"]);
  });
});

describe("createSamplingPayloadHook", () => {
  it("returns undefined when nothing is configured, so the option stays off", () => {
    expect(createSamplingPayloadHook(undefined)).toBeUndefined();
    expect(createSamplingPayloadHook({})).toBeUndefined();
  });

  it("injects parameters and reports each drop reason only once", () => {
    const onDrop = vi.fn();
    const hook = createSamplingPayloadHook({ temperature: 0.3, top_k: 40 }, onDrop);
    expect(hook).toBeDefined();

    const model = { api: "openai-responses", provider: "openai" };
    const first = hook!({ model: "gpt-5.5" }, model);
    const second = hook!({ model: "gpt-5.5" }, model);

    expect(first).toMatchObject({ temperature: 0.3 });
    expect(second).toMatchObject({ temperature: 0.3 });
    expect(onDrop).toHaveBeenCalledTimes(1);
    expect(onDrop.mock.calls[0][0]).toContain("top_k");
  });

  describe("Claude models from pi's catalog that reject temperature", () => {
    // Real catalog entries, so the test follows pi's own compat flags.
    const rejecting = ["claude-opus-4-7", "claude-sonnet-5", "claude-opus-5-5", "claude-haiku-5-5"];

    for (const id of rejecting) {
      it(`agent hook: does not send temperature to ${id}`, () => {
        const model = getBuiltinModel("anthropic", id as never);
        expect(model).toBeDefined();
        const onDrop = vi.fn();
        const hook = createSamplingPayloadHook({ temperature: 0.3, top_p: 0.9 }, onDrop)!;
        const next = hook({ model: id, max_tokens: 4096, thinking: { type: "adaptive" } }, model);
        expect(next).not.toHaveProperty("temperature");
        expect(next).toMatchObject({ top_p: 0.9 });
        expect(onDrop).toHaveBeenCalledWith(
          "sampling parameter temperature ignored: this Claude model does not accept temperature",
        );
      });
    }

    it("one-shot hook: passes top_p/top_k and adds no temperature", () => {
      // oneshot-llm.ts gives the hook only top_p/top_k; pi drops temperature itself.
      const model = getBuiltinModel("anthropic", "claude-opus-4-7" as never);
      const onDrop = vi.fn();
      const hook = createSamplingPayloadHook({ top_p: 0.9, top_k: 40 }, onDrop)!;
      const next = hook({ model: "claude-opus-4-7", max_tokens: 4096 }, model);
      expect(next).toMatchObject({ top_p: 0.9, top_k: 40 });
      expect(next).not.toHaveProperty("temperature");
      expect(onDrop).not.toHaveBeenCalled();
    });

    it("agent hook: still sends temperature to a Claude model that accepts it", () => {
      const model = getBuiltinModel("anthropic", "claude-sonnet-4-6" as never);
      expect(model).toBeDefined();
      const hook = createSamplingPayloadHook({ temperature: 0.3 })!;
      expect(hook({ model: "claude-sonnet-4-6", max_tokens: 4096 }, model)).toMatchObject({ temperature: 0.3 });
    });
  });

  it("tolerates a model object it does not recognise", () => {
    const hook = createSamplingPayloadHook({ temperature: 0.3 });
    expect(hook!({ model: "m" }, null)).toBeUndefined();
  });
});
