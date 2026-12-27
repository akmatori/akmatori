/**
 * The "Test" button of an LLM configuration, from the API's WebSocket frame to
 * the provider and back. Real pi SDK and real HTTP; only the provider is a
 * local stand-in, so no request leaves the machine.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import * as fs from "node:fs";
import * as http from "node:http";
import * as net from "node:net";
import * as os from "node:os";
import * as path from "node:path";
import type { AddressInfo } from "node:net";
import { WebSocketServer } from "ws";
import { classifyLLMError, testLLM } from "../src/llm-test.js";
import { Orchestrator } from "../src/orchestrator.js";
import { applyProxyConfig } from "../src/proxy.js";
import type { LLMSettings, ProxyConfig, WebSocketMessage } from "../src/types.js";

const KEY = "right-key-1234567890";
const WRONG_KEY = "wrong-key-0987654321";

interface Seen {
  url: string;
  body: any;
}

const proxyTo = (url: string, llmEnabled = true): ProxyConfig => ({
  url,
  no_proxy: "",
  llm_enabled: llmEnabled,
  slack_enabled: false,
  zabbix_enabled: false,
  victoria_metrics_enabled: false,
});

describe("LLM configuration test", () => {
  let root: string;
  let provider: http.Server;
  let base: string;
  let seen: Seen[];
  let logged: string[];
  /** Replaces the stand-in's normal answer. */
  let override: ((res: http.ServerResponse, key: string) => void) | undefined;
  const servers: http.Server[] = [];

  async function listen(server: http.Server): Promise<string> {
    servers.push(server);
    await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
    return `http://127.0.0.1:${(server.address() as AddressInfo).port}`;
  }

  /** An OpenAI-compatible provider that quotes the key it got in every error. */
  function answer(req: http.IncomingMessage, res: http.ServerResponse) {
    let raw = "";
    req.on("data", (chunk) => (raw += chunk));
    req.on("end", () => {
      const body = JSON.parse(raw);
      seen.push({ url: req.url ?? "", body });
      const key = (req.headers.authorization ?? "").replace("Bearer ", "");
      const fail = (status: number, error: unknown) => {
        res.writeHead(status, { "Content-Type": "application/json" });
        res.end(JSON.stringify({ error }));
      };
      if (override) return override(res, key);
      if (key !== KEY) {
        return fail(401, { message: `Incorrect API key provided: ${key}`, code: "invalid_api_key" });
      }
      if (body.model !== "good-model") {
        return fail(404, { message: `The model \`${body.model}\` does not exist (key ${key})`, code: "model_not_found" });
      }
      const chunk = { id: "c1", object: "chat.completion.chunk", created: 1, model: "m" };
      res.writeHead(200, { "Content-Type": "text/event-stream" });
      res.write(`data: ${JSON.stringify({ ...chunk, choices: [{ index: 0, delta: { role: "assistant", content: "OK" }, finish_reason: null }] })}\n\n`);
      res.end(`data: ${JSON.stringify({ ...chunk, choices: [{ index: 0, delta: {}, finish_reason: "length" }] })}\n\ndata: [DONE]\n\n`);
    });
  }

  const settings = (over: Partial<LLMSettings> = {}): LLMSettings => ({
    provider: "custom",
    api_key: KEY,
    model: "good-model",
    thinking_level: "medium",
    base_url: `${base}/v1`,
    ...over,
  });

  beforeEach(async () => {
    root = fs.mkdtempSync(path.join(os.tmpdir(), "akmatori-llm-test-"));
    vi.stubEnv("PI_CODING_AGENT_DIR", root);
    seen = [];
    logged = [];
    override = undefined;
    for (const level of ["log", "info", "warn", "error", "debug"] as const) {
      vi.spyOn(console, level).mockImplementation((...args: unknown[]) => {
        logged.push(args.map(String).join(" "));
      });
    }
    provider = http.createServer(answer);
    base = await listen(provider);
  });

  afterEach(() => {
    applyProxyConfig(undefined);
    for (const server of servers.splice(0)) {
      server.closeAllConnections();
      server.close();
    }
    vi.restoreAllMocks();
    vi.unstubAllEnvs();
    fs.rmSync(root, { recursive: true, force: true });
  });

  it("right key: works, with exactly one small request", async () => {
    const result = await testLLM(settings({ temperature: 0.3, max_tokens: 9000 }), undefined);

    expect(result).toEqual({ ok: true, message: "The model answered. This configuration works." });
    expect(seen).toHaveLength(1);
    expect(seen[0].url).toBe("/v1/chat/completions");
    // The configured settings an investigation sends, but never a larger answer.
    expect(seen[0].body).toMatchObject({ temperature: 0.3, reasoning_effort: "medium", max_completion_tokens: 16 });
    expect(seen[0].body.messages).toHaveLength(1);
    expect(seen[0].body.tools).toHaveLength(1);
  });

  it("keeps the thinking budget of a Claude model small, but above Anthropic's minimum of 1024", async () => {
    override = (res) => res.writeHead(500).end();
    await testLLM(
      settings({ provider: "anthropic", model: "claude-haiku-4-5", thinking_level: "high", base_url: base }),
      undefined,
    );
    expect(seen).toHaveLength(1);
    expect(seen[0].body).toMatchObject({ max_tokens: 2064, thinking: { budget_tokens: 1040 } });
  });

  it("wrong key", async () => {
    const result = await testLLM(settings({ api_key: WRONG_KEY }), undefined);
    expect(result).toMatchObject({ ok: false, reason: "invalid_key" });
    expect(seen).toHaveLength(1);
  });

  it("unknown model", async () => {
    const result = await testLLM(settings({ model: "no-such-model" }), undefined);
    expect(result).toMatchObject({ ok: false, reason: "unknown_model" });
    expect(result.message).toContain("no-such-model");
    expect(seen).toHaveLength(1);
  });

  it("unreachable address", async () => {
    // A port that was free a moment ago: nothing listens on it.
    const closed = http.createServer();
    const url = await listen(closed);
    await new Promise((resolve) => closed.close(resolve));

    const result = await testLLM(settings({ base_url: `${url}/v1` }), undefined);
    expect(result).toMatchObject({ ok: false, reason: "unreachable" });
    expect(seen).toHaveLength(0);
  });

  it("timeout: no answer at all, and an answer that stops halfway", async () => {
    for (const stall of [
      () => {},
      (res: http.ServerResponse) => {
        res.writeHead(200, { "Content-Type": "text/event-stream" });
        res.write(": waiting\n\n");
      },
    ]) {
      override = stall;
      const startedAt = Date.now();
      const result = await testLLM(settings(), undefined, 400);
      expect(result).toMatchObject({ ok: false, reason: "timeout" });
      expect(Date.now() - startedAt).toBeLessThan(3_000);
    }
  });

  it("uses the proxy of the LLM settings, and only when it is on for LLM calls", async () => {
    // The host exists only for the proxy, so an answer proves the way it took.
    let proxied = 0;
    const proxy = http.createServer((req, res) => {
      proxied++;
      answer(req, res);
    });
    proxy.on("connect", (_req, socket: net.Socket) => {
      proxied++;
      const { port } = provider.address() as AddressInfo;
      const upstream = net.connect(port, "127.0.0.1", () => {
        socket.write("HTTP/1.1 200 Connection Established\r\n\r\n");
        socket.pipe(upstream).pipe(socket);
      });
      upstream.on("error", () => socket.destroy());
      socket.on("error", () => upstream.destroy());
    });
    const proxyUrl = await listen(proxy);

    const viaProxy = await testLLM(settings({ base_url: "http://llm.invalid/v1" }), proxyTo(proxyUrl));
    expect(viaProxy.ok).toBe(true);
    expect(proxied).toBe(1);

    const direct = await testLLM(settings(), proxyTo(proxyUrl, false));
    expect(direct.ok).toBe(true);
    expect(proxied).toBe(1);
  });

  it("answers the API's frame, and the key is in no answer and no log line", async () => {
    const wss = new WebSocketServer({ port: 0, host: "127.0.0.1" });
    await new Promise((resolve) => wss.once("listening", resolve));
    const frames: string[] = [];
    let send!: (msg: Partial<WebSocketMessage>) => void;
    const connected = new Promise<void>((resolve) => {
      wss.on("connection", (socket) => {
        send = (msg) => socket.send(JSON.stringify(msg));
        socket.on("message", (data) => frames.push(data.toString()));
        resolve();
      });
    });
    const worker = new Orchestrator({
      apiWsUrl: `ws://127.0.0.1:${(wss.address() as AddressInfo).port}`,
      mcpGatewayUrl: "http://127.0.0.1:9",
      workspaceDir: root,
      logger: (line) => logged.push(line),
    });
    try {
      await worker.start();
      await connected;
      const request = async (id: string, over: Partial<WebSocketMessage>) => {
        send({
          type: "llm_test_request", request_id: id, timeout_ms: 5_000,
          provider: "custom", api_key: KEY, model: "good-model", base_url: `${base}/v1`, ...over,
        });
        return vi.waitFor(() => {
          const reply = frames.map((f) => JSON.parse(f) as WebSocketMessage).find((m) => m.request_id === id);
          expect(reply?.type).toBe("llm_test_response");
          return reply!.llm_test!;
        }, { timeout: 5_000 });
      };

      expect(await request("t-ok", {})).toMatchObject({ ok: true });
      expect(await request("t-key", { api_key: WRONG_KEY })).toMatchObject({ reason: "invalid_key" });
      expect(await request("t-model", { model: "nope" })).toMatchObject({ reason: "unknown_model" });
      // The key typed into the model field by mistake.
      expect(await request("t-swap", { model: KEY })).toMatchObject({ reason: "unknown_model" });
      // Errors whose text is shown to the operator.
      for (const [id, status, reason] of [
        ["t-403", 403, "access_denied"],
        ["t-429", 429, "rate_limited"],
        ["t-500", 500, "provider_error"],
      ] as const) {
        override = (res, key) => {
          res.writeHead(status, { "Content-Type": "application/json" });
          res.end(JSON.stringify({ error: { message: `Refused for ${key}` } }));
        };
        const result = await request(id, {});
        expect(result).toMatchObject({ ok: false, reason });
        expect(result.message).toContain("Refused for [REDACTED]");
      }
      expect(logged.join("\n")).toContain("llm_test_request t-key: invalid_key");
    } finally {
      await worker.stop();
      wss.close();
    }

    const everything = [...frames, ...logged].join("\n");
    expect(everything).not.toContain(KEY);
    expect(everything).not.toContain(WRONG_KEY);
  });
});

describe("classifyLLMError", () => {
  // Error texts as pi writes them for the body each provider documents.
  it.each([
    ["OpenAI API error (401): 401 status code (no body)", "invalid_key"],
    ['401 {"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}', "invalid_key"],
    ['{"error":{"code":400,"message":"API key not valid. Please pass a valid API key.","status":"INVALID_ARGUMENT"}}', "invalid_key"],
    ['OpenAI API error (429): {"message":"You exceeded your current quota, please check your plan and billing details.","code":"insufficient_quota"}', "no_credit"],
    ['400 {"type":"error","error":{"type":"invalid_request_error","message":"Your credit balance is too low to access the Anthropic API."}}', "no_credit"],
    ['402: {"message":"Insufficient credits","code":402}', "no_credit"],
    ['404 {"type":"error","error":{"type":"not_found_error","message":"model: nope"}}', "unknown_model"],
    ['{"error":{"code":404,"message":"models/nope is not found for API version v1beta","status":"NOT_FOUND"}}', "unknown_model"],
    ['400: {"message":"nope is not a valid model ID","code":400}', "unknown_model"],
    ["404 404 page not found", "not_found"],
    ['{"error":{"message":"","code":403,"status":"Forbidden"}}', "access_denied"],
    ['429: {"message":"Rate limit reached for requests"}', "rate_limited"],
    ["Connection error.: connect ECONNREFUSED 127.0.0.1:1", "unreachable"],
    ["fetch failed: getaddrinfo ENOTFOUND llm.example.com", "unreachable"],
    ["Request timed out.", "timeout"],
    ["502 upstream connection error", "provider_error"],
    ['400: {"message":"\\"auto\\" tool choice requires --enable-auto-tool-choice"}', "provider_error"],
  ])("%s → %s", (error, reason) => {
    expect(classifyLLMError(error)).toBe(reason);
  });
});
