/**
 * The fallback LLM takes over a running session (issue #125), against the real
 * pi SDK: only `fetch` is stubbed. The mocked tests in agent-runner.test.ts
 * cannot show what pi sends after setModel(): the base URL, the credential and
 * the conversation.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import { AgentRunner, type ExecuteParams } from "../src/agent-runner.js";
import { primaryBreaker } from "../src/llm-fallback.js";
import type { LLMSettings } from "../src/types.js";

interface SentRequest {
  url: string;
  authorization: string | null;
  body: any;
}

// Fallback-eligible, but not on pi's own retry list, so the test does not wait
// for pi's backoff.
const OUTAGE = "connect EHOSTUNREACH 10.0.0.1:443";

const primary: LLMSettings = {
  provider: "custom",
  name: "Primary",
  model: "primary-model",
  api_key: "primary-key",
  base_url: "https://primary.test/v1",
  thinking_level: "off",
  temperature: 0.1,
};

const customBackup: LLMSettings = {
  provider: "custom",
  name: "Backup",
  model: "backup-model",
  api_key: "backup-key",
  base_url: "https://backup.test/v1",
  thinking_level: "off",
};

function sse(events: unknown[]): Response {
  return new Response(events.map((e) => `data: ${JSON.stringify(e)}\n\n`).join(""), {
    headers: { "Content-Type": "text/event-stream" },
  });
}

function completion(delta: unknown, finishReason: string, promptTokens = 10): Response {
  const base = { id: "c1", object: "chat.completion.chunk", created: 1, model: "m" };
  return sse([
    { ...base, choices: [{ index: 0, delta, finish_reason: null }] },
    {
      ...base,
      choices: [{ index: 0, delta: {}, finish_reason: finishReason }],
      usage: { prompt_tokens: promptTokens, completion_tokens: 5, total_tokens: promptTokens + 5 },
    },
  ]);
}

describe("fallback LLM continues a session on the real pi SDK", () => {
  let root: string;
  let workDir: string;
  let marker: string;
  let requests: SentRequest[];

  beforeEach(() => {
    root = fs.mkdtempSync(path.join(os.tmpdir(), "akmatori-session-fallback-"));
    workDir = path.join(root, "work");
    marker = path.join(workDir, "marker");
    fs.mkdirSync(workDir);
    fs.mkdirSync(path.join(root, "agent"));
    vi.stubEnv("PI_CODING_AGENT_DIR", path.join(root, "agent"));
    primaryBreaker.reset();
    requests = [];
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.unstubAllEnvs();
    fs.rmSync(root, { recursive: true, force: true });
  });

  /**
   * The primary asks for one bash call that appends to the marker file, then
   * fails with `outage`. `answer` serves every other host. `firstTurn` sets the
   * text and the reported prompt size of the primary's one good turn.
   */
  function stubProviders(
    answer: (request: Request) => Response | Promise<Response>,
    firstTurn: { content?: string; promptTokens?: number } = {},
    outage = OUTAGE,
  ) {
    vi.stubGlobal("fetch", async (input: string | URL | Request, init?: RequestInit) => {
      const request = new Request(input, init);
      const raw = await request.text();
      let body: unknown;
      try {
        body = JSON.parse(raw);
      } catch {
        body = raw; // compressed Codex body
      }
      requests.push({ url: request.url, authorization: request.headers.get("authorization"), body });
      if (!request.url.startsWith("https://primary.test/")) return answer(request);
      if (requests.length > 1) return Response.json({ error: { message: outage } }, { status: 400 });
      return completion(
        {
          role: "assistant",
          content: firstTurn.content,
          tool_calls: [{
            index: 0,
            id: "call_1",
            type: "function",
            function: { name: "bash", arguments: JSON.stringify({ command: `echo ran >> '${marker}'; echo tool-output` }) },
          }],
        },
        "tool_calls",
        firstTurn.promptTokens,
      );
    });
  }

  /** An operator extension that hands its context to `handler` on every `event`. */
  function installExtension(event: "agent_start" | "agent_end", handler: (ctx: { abort(): void }) => void) {
    vi.stubGlobal("akmatoriTestHandler", handler);
    fs.mkdirSync(path.join(root, "agent", "extensions"));
    fs.writeFileSync(
      path.join(root, "agent", "extensions", "hook.js"),
      `export default (pi) => pi.on("${event}", (_event, ctx) => { globalThis.akmatoriTestHandler(ctx); });`,
    );
  }

  function execute(
    fallback: LLMSettings,
    runner = new AgentRunner({ mcpGatewayUrl: "http://gateway.test" }),
    llmSettings = primary,
    onEvent?: ExecuteParams["onEvent"],
  ) {
    return runner.execute({
      incidentId: "inc-125",
      task: "Restart the service",
      llmSettings,
      fallbackLlmSettings: fallback,
      workDir,
      onOutput: () => {},
      onEvent,
    });
  }

  it("sends the conversation to the fallback's own endpoint when both configs are custom", async () => {
    stubProviders(() => completion({ role: "assistant", content: "Service restarted." }, "stop"));
    const result = await execute({
      provider: "custom",
      name: "Backup",
      model: "backup-model",
      api_key: "backup-key",
      base_url: "https://backup.test/v1",
      thinking_level: "off",
      temperature: 0.9,
    });

    expect(result.error).toBeUndefined();
    expect(result.response).toBe("Service restarted.");
    expect(result.llm_model).toBe("backup-model");
    expect(result.llm_fallback_from).toBe("custom/primary-model");
    expect(result.llm_fallback_reason).toContain("EHOSTUNREACH");
    expect(result.tokens_used).toBe(30);

    expect(requests.map((r) => [r.url, r.authorization, r.body.model, r.body.temperature])).toEqual([
      ["https://primary.test/v1/chat/completions", "Bearer primary-key", "primary-model", 0.1],
      ["https://primary.test/v1/chat/completions", "Bearer primary-key", "primary-model", 0.1],
      ["https://backup.test/v1/chat/completions", "Bearer backup-key", "backup-model", 0.9],
    ]);
    // The tool ran once, and the fallback sees its call and its result. The
    // failed assistant message is not in the request.
    expect(fs.readFileSync(marker, "utf8")).toBe("ran\n");
    const messages = requests[2].body.messages as any[];
    expect(messages.map((m) => m.role)).toEqual(["system", "user", "assistant", "tool", "user"]);
    expect(messages[2].tool_calls[0].function.name).toBe("bash");
    expect(JSON.stringify(messages[3].content)).toContain("tool-output");
    expect(JSON.stringify(messages[4].content)).toContain("Continue the task");
    expect(JSON.stringify(messages)).not.toContain("EHOSTUNREACH");
  });

  it.each(["the runner", "an extension"])("reports a run that %s aborts before the fallback's first token as cancelled", async (by) => {
    // ctx.abort() stops the session without going through runner.cancel().
    let extensionAbort!: () => void;
    installExtension("agent_start", (ctx) => (extensionAbort = () => ctx.abort()));
    let started!: () => void;
    const inRequest = new Promise<void>((resolve) => (started = resolve));
    stubProviders(
      (request) =>
        new Promise<Response>((_resolve, reject) => {
          request.signal.addEventListener("abort", () => reject(request.signal.reason));
          started();
        }),
      { content: "The root cause is" },
    );
    const runner = new AgentRunner({ mcpGatewayUrl: "http://gateway.test" });
    const run = execute(customBackup, runner);
    await inRequest;
    if (by === "the runner") await runner.cancel("inc-125");
    else extensionAbort();
    const result = await run;

    expect(result.error).toBe("Execution cancelled");
    expect(result.llm_model).toBe("backup-model");
    expect(requests.filter((r) => r.url.startsWith("https://backup.test/"))).toHaveLength(1);
    expect(fs.readFileSync(marker, "utf8")).toBe("ran\n");
    expect(runner.hasActiveSession("inc-125")).toBe(false);
  });

  it("does not continue a run that an extension aborts while the primary waits to retry", async () => {
    let extensionAbort!: () => void;
    installExtension("agent_start", (ctx) => (extensionAbort = () => ctx.abort()));
    // On pi's retry list, unlike OUTAGE.
    stubProviders(
      () => completion({ role: "assistant", content: "Service restarted." }, "stop"),
      {},
      "503 Service Unavailable",
    );
    let retries = 0;
    const result = await execute(customBackup, undefined, primary, (event) => {
      if (event.type !== "auto_retry_start") return;
      retries++;
      queueMicrotask(extensionAbort); // pi starts the wait right after this event
    });

    expect(retries).toBe(1);
    expect(result.error).toContain("503 Service Unavailable");
    expect(result.llm_model).toBe("primary-model");
    expect(result.llm_fallback_from).toBeUndefined();
    expect(requests.map((r) => new URL(r.url).host)).toEqual(["primary.test", "primary.test"]);
    expect(fs.readFileSync(marker, "utf8")).toBe("ran\n");
  });

  it("reports a run that an extension aborts after the fallback's last message as cancelled", async () => {
    installExtension("agent_end", (ctx) => {
      if (requests.some((r) => r.url.startsWith("https://backup.test/"))) ctx.abort();
    });
    stubProviders(() => completion({ role: "assistant", content: "Service restarted." }, "stop"));
    const result = await execute(customBackup);

    expect(result.error).toBe("Execution cancelled");
    expect(result.llm_model).toBe("backup-model");
    expect(requests).toHaveLength(3);
    expect(fs.readFileSync(marker, "utf8")).toBe("ran\n");
  });

  it.each(["cancelled", "disposed", "replaced", "replaced without a fallback"])("sends nothing to the fallback when the run is %s during prompt preflight", async (how) => {
    // An operator extension whose input handler holds the continue prompt.
    fs.mkdirSync(path.join(root, "agent", "extensions"));
    fs.writeFileSync(
      path.join(root, "agent", "extensions", "gate.js"),
      `export default (pi) => pi.on("input", async (event) => {
        await globalThis.akmatoriTestInputGate(event.text);
        return { action: "continue" };
      });`,
    );
    let release!: () => void;
    const released = new Promise<void>((resolve) => (release = resolve));
    let entered!: () => void;
    const inPreflight = new Promise<void>((resolve) => (entered = resolve));
    vi.stubGlobal("akmatoriTestInputGate", async (text: string) => {
      if (!text.includes("Continue the task")) return;
      entered();
      await released;
    });
    stubProviders(() => completion({ role: "assistant", content: "Service restarted." }, "stop"));

    const runner = new AgentRunner({ mcpGatewayUrl: "http://gateway.test" });
    const run = execute(customBackup, runner);
    await inPreflight;
    if (how === "cancelled") {
      await runner.cancel("inc-125");
    } else if (how === "disposed") {
      await runner.dispose();
    } else {
      const replacement = await runner.execute({
        incidentId: "inc-125",
        task: "Newer task",
        llmSettings: { ...customBackup, base_url: "https://replacement.test/v1" },
        fallbackLlmSettings: how === "replaced" ? customBackup : undefined,
        workDir,
        onOutput: () => {},
      });
      expect(replacement.response).toBe("Service restarted.");
    }
    release();
    const result = await run;

    expect(result.error).toBe("Execution cancelled");
    // Both runs share the work directory: the export belongs to the newest run.
    const exported = fs.readFileSync(path.join(workDir, "session_export.jsonl"), "utf8");
    if (how === "cancelled" || how === "disposed") {
      expect(exported).toContain("Restart the service");
    } else {
      expect(exported).toContain("Newer task");
      expect(exported).toContain("Service restarted.");
      expect(exported).not.toContain("Restart the service");
    }
    expect(requests.filter((r) => r.url.startsWith("https://backup.test/"))).toEqual([]);
    expect(fs.readFileSync(marker, "utf8")).toBe("ran\n");
    expect(runner.hasActiveSession("inc-125")).toBe(false);
  });

  const codex: LLMSettings = {
    provider: "openai-codex",
    name: "ChatGPT",
    model: "gpt-6.1-sol",
    api_key: "",
    thinking_level: "medium",
  };

  /** Store a ChatGPT sign-in; returns its access token. */
  function signInToCodex(): string {
    const claims = { "https://api.openai.com/auth": { chatgpt_account_id: "test-account" } };
    const token = `h.${Buffer.from(JSON.stringify(claims)).toString("base64url")}.s`;
    fs.writeFileSync(
      path.join(root, "agent", "akmatori-codex-auth.json"),
      JSON.stringify({
        "openai-codex": { type: "oauth", access: token, refresh: "r", expires: Date.now() + 3_600_000, accountId: "test-account" },
      }),
      { mode: 0o600 },
    );
    return token;
  }

  const codexAnswer = () =>
    sse([
      {
        type: "response.output_item.done",
        output_index: 0,
        item: { type: "message", id: "msg_1", content: [{ type: "output_text", text: "Service restarted." }] },
      },
      { type: "response.completed", response: { id: "resp_1", status: "completed" } },
    ]);

  it("continues on a Codex fallback over SSE", async () => {
    const token = signInToCodex();
    const webSocket = vi.fn();
    vi.stubGlobal("WebSocket", webSocket);
    stubProviders(codexAnswer);
    const result = await execute(codex);

    expect(result.error).toBeUndefined();
    expect(result.response).toBe("Service restarted.");
    expect(result.llm_provider).toBe("openai-codex");
    expect(requests).toHaveLength(3);
    expect(requests[2].url).toBe("https://chatgpt.com/backend-api/codex/responses");
    expect(requests[2].authorization).toBe(`Bearer ${token}`);
    expect(webSocket).not.toHaveBeenCalled();
    expect(fs.readFileSync(marker, "utf8")).toBe("ran\n");
  });

  it("compacts over SSE when the conversation does not fit the Codex fallback", async () => {
    const token = signInToCodex();
    const webSocket = vi.fn();
    vi.stubGlobal("WebSocket", webSocket);
    // Fits the primary's 1M window, not the fallback's. The long text is more
    // than pi keeps uncompacted, so there is something to summarize.
    stubProviders(codexAnswer, { content: "x".repeat(100_000), promptTokens: 600_000 });
    const result = await execute(codex, undefined, {
      ...primary,
      provider: "openrouter",
      model: "google/gemini-2.5-pro",
    });

    expect(result.error).toBeUndefined();
    expect(result.response).toBe("Service restarted.");
    expect(fs.readFileSync(path.join(workDir, "session_export.jsonl"), "utf8")).toContain('"type":"compaction"');
    // The summary, then the continuation; both with the stored sign-in.
    expect(requests.slice(2).map((r) => [r.url, r.authorization])).toEqual([
      ["https://chatgpt.com/backend-api/codex/responses", `Bearer ${token}`],
      ["https://chatgpt.com/backend-api/codex/responses", `Bearer ${token}`],
    ]);
    expect(webSocket).not.toHaveBeenCalled();
    expect(fs.readFileSync(marker, "utf8")).toBe("ran\n");
  });

  it("keeps the primary's error when the Codex fallback has no sign-in", async () => {
    stubProviders(() => {
      throw new Error("no request expected");
    });
    const result = await execute(codex);

    expect(result.error).toContain("EHOSTUNREACH");
    expect(result.llm_model).toBe("primary-model");
    expect(result.llm_fallback_from).toBeUndefined();
    expect(result.full_log).toContain("not replaying the run on fallback");
    expect(requests).toHaveLength(2);
    expect(fs.readFileSync(marker, "utf8")).toBe("ran\n");
  });
});
