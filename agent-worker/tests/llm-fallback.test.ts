import { describe, it, expect } from "vitest";
import {
  PrimaryCircuitBreaker,
  describeLLM,
  emptyStopFailure,
  isFallbackEligibleError,
  shortError,
} from "../src/llm-fallback.js";
import type { AssistantMessage } from "@earendil-works/pi-ai";

describe("isFallbackEligibleError", () => {
  it.each([
    "500 status code (no body)",
    "502 Bad Gateway",
    "503 Service Unavailable",
    "Connection error.",
    "connect ECONNREFUSED 10.0.0.1:443",
    "fetch failed",
    "terminated",
    "Request timed out.",
    "429 Too Many Requests",
  ])("accepts %s", (err) => {
    expect(isFallbackEligibleError(err)).toBe(true);
  });

  it.each([
    "",
    undefined,
    "401 Incorrect API key provided",
    "403 Forbidden",
    "400 This model's maximum context length is 128000 tokens",
    "400 prompt is too long: 210000 tokens > 200000 maximum",
    "insufficient_quota: You exceeded your current quota",
    "404 model not found",
    "Execution cancelled",
  ])("rejects %s", (err) => {
    expect(isFallbackEligibleError(err)).toBe(false);
  });
});

describe("emptyStopFailure", () => {
  const msg = (content: unknown[], rawStopReason?: string, stopReason = "stop") =>
    ({ role: "assistant", content, stopReason, rawStopReason }) as unknown as AssistantMessage;
  const thinking = [{ type: "thinking", thinking: "…" }];

  it("flags an empty stop with a failure native reason, and the text is fallback-eligible", () => {
    const err = emptyStopFailure(msg(thinking, "stop.insufficient_system_resource"));
    expect(err).toBe("OpenRouter returned an empty response (native_finish_reason: insufficient_system_resource)");
    expect(isFallbackEligibleError(err)).toBe(true);
    expect(emptyStopFailure(msg([], "stop.OTHER"))).toContain("OTHER");
  });

  it.each([
    ["clean native reason", msg(thinking, "stop.end_turn")],
    ["clean native reason, other case", msg([], "stop.STOP_SEQUENCE")],
    ["no native reason", msg([], undefined)],
    ["visible text", msg([{ type: "text", text: "answer" }], "stop.insufficient_system_resource")],
    ["a tool call", msg([{ type: "toolCall", id: "1", name: "x", arguments: {} }], "stop.OTHER")],
    ["not a stop", msg([], "length.max_tokens", "length")],
  ])("ignores %s", (_name, m) => {
    expect(emptyStopFailure(m)).toBeUndefined();
  });
});

describe("PrimaryCircuitBreaker", () => {
  it("opens after the threshold and closes on a successful probe", () => {
    let now = 1_000;
    const breaker = new PrimaryCircuitBreaker(3, 60_000, () => now);
    breaker.recordFailure("k");
    breaker.recordFailure("k");
    expect(breaker.shouldSkipPrimary("k")).toBe(false);
    breaker.recordFailure("k");
    expect(breaker.shouldSkipPrimary("k")).toBe(true);
    expect(breaker.shouldSkipPrimary("other")).toBe(false);

    now += 60_001;
    expect(breaker.shouldSkipPrimary("k")).toBe(false); // this caller probes
    breaker.recordSuccess("k");
    expect(breaker.shouldSkipPrimary("k")).toBe(false);
    expect(breaker.failures("k")).toBe(0);
  });

  it("admits only one probe in the half-open state", () => {
    let now = 1_000;
    const breaker = new PrimaryCircuitBreaker(1, 60_000, () => now);
    breaker.recordFailure("k");
    now += 60_001;
    expect(breaker.shouldSkipPrimary("k")).toBe(false); // probe admitted
    expect(breaker.shouldSkipPrimary("k")).toBe(true); // others keep the fallback
    expect(breaker.shouldSkipPrimary("k")).toBe(true);

    breaker.recordFailure("k"); // failed probe re-opens at once
    expect(breaker.shouldSkipPrimary("k")).toBe(true);
    now += 60_001;
    expect(breaker.shouldSkipPrimary("k")).toBe(false); // next probe
  });

  it("frees the probe slot on a non-outage error and replaces a lost probe", () => {
    let now = 1_000;
    const breaker = new PrimaryCircuitBreaker(1, 60_000, () => now);
    breaker.recordFailure("k");
    now += 60_001;
    expect(breaker.shouldSkipPrimary("k")).toBe(false);
    breaker.releaseProbe("k");
    expect(breaker.shouldSkipPrimary("k")).toBe(false); // slot free again
    // This probe never reports: after another window a new probe may go.
    expect(breaker.shouldSkipPrimary("k")).toBe(true);
    now += 60_001;
    expect(breaker.shouldSkipPrimary("k")).toBe(false);
  });
});

describe("describeLLM / shortError", () => {
  it("prefers the operator's config name", () => {
    expect(describeLLM({ provider: "openai", model: "gpt-5.5", api_key: "k", thinking_level: "medium" })).toBe(
      "openai/gpt-5.5",
    );
    expect(
      describeLLM({ provider: "openai", model: "gpt-5.5", api_key: "k", thinking_level: "medium", name: "Main" }),
    ).toBe("Main (openai/gpt-5.5)");
  });

  it("keeps the error on one short line", () => {
    expect(shortError("a\n  b")).toBe("a b");
    expect(shortError("x".repeat(500)).length).toBe(200);
    // A secret near the cut: masked whole or left out, never a part of a mark.
    for (let length = 150; length < 200; length++) {
      const error = shortError(`${"x".repeat(length)} password=hunter2&Kq9 rejected by the provider`);
      expect(error).toMatch(/^x+ ?(?:password=?|p[a-z]*)?(?:\[MASKED:password#[0-9a-f]{6}\][^[]*)?…?$/);
    }
  });
});
