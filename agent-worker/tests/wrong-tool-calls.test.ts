/**
 * Slightly wrong tool calls, from the model to the gateway: the real pi SDK
 * with a scripted model (`fetch` is stubbed) and a stub gateway on localhost.
 * The checks read what the model gets back in its next request.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import * as fs from "node:fs";
import * as http from "node:http";
import type { AddressInfo } from "node:net";
import * as os from "node:os";
import * as path from "node:path";
import { AgentRunner } from "../src/agent-runner.js";

type Turn = { text?: string; tool?: string; args?: unknown };

function completion(turn: Turn): Response {
  const base = { id: "c1", object: "chat.completion.chunk", created: 1, model: "m" };
  const delta = {
    role: "assistant",
    content: turn.text,
    ...(turn.tool
      ? {
          tool_calls: [
            { index: 0, id: "call_1", type: "function", function: { name: turn.tool, arguments: JSON.stringify(turn.args ?? {}) } },
          ],
        }
      : {}),
  };
  const events = [
    { ...base, choices: [{ index: 0, delta, finish_reason: null }] },
    {
      ...base,
      choices: [{ index: 0, delta: {}, finish_reason: turn.tool ? "tool_calls" : "stop" }],
      usage: { prompt_tokens: 10, completion_tokens: 5, total_tokens: 15 },
    },
  ];
  return new Response(events.map((e) => `data: ${JSON.stringify(e)}\n\n`).join(""), {
    headers: { "Content-Type": "text/event-stream" },
  });
}

describe("slightly wrong tool calls on the real pi SDK", () => {
  let root: string;
  let workDir: string;
  let gateway: http.Server;
  /** Params of every tools/call that reached the stub gateway. */
  let received: unknown[];
  /** Bodies of the requests to the model. */
  let requests: any[];
  let runLog: string;

  beforeEach(async () => {
    root = fs.mkdtempSync(path.join(os.tmpdir(), "akmatori-wrong-calls-"));
    workDir = path.join(root, "work");
    fs.mkdirSync(workDir);
    fs.mkdirSync(path.join(root, "agent"));
    vi.stubEnv("PI_CODING_AGENT_DIR", path.join(root, "agent"));
    received = [];
    requests = [];
    gateway = http.createServer((req, res) => {
      let body = "";
      req.on("data", (chunk) => (body += chunk));
      req.on("end", () => {
        const rpc = JSON.parse(body);
        received.push(rpc.params);
        res.end(JSON.stringify({ jsonrpc: "2.0", id: rpc.id, result: { content: [{ type: "text", text: '"stub answer"' }] } }));
      });
    });
    await new Promise<void>((resolve) => gateway.listen(0, "127.0.0.1", resolve));
  });

  afterEach(async () => {
    await new Promise((resolve) => gateway.close(resolve));
    vi.unstubAllGlobals();
    vi.unstubAllEnvs();
    fs.rmSync(root, { recursive: true, force: true });
  });

  /** One run in which the model gives these turns, one after the other. */
  async function run(...turns: Turn[]) {
    vi.stubGlobal("fetch", async (input: string | URL | Request, init?: RequestInit) => {
      requests.push(JSON.parse(await new Request(input, init).text()));
      const turn = turns[requests.length - 1];
      if (!turn) throw new Error("the scripted model has no more turns");
      return completion(turn);
    });
    return new AgentRunner({ mcpGatewayUrl: `http://127.0.0.1:${(gateway.address() as AddressInfo).port}` }).execute({
      incidentId: "inc-wrong-calls",
      task: "Find the cause",
      llmSettings: {
        provider: "custom",
        model: "scripted",
        api_key: "key",
        base_url: "https://model.test/v1",
        thinking_level: "off",
      },
      workDir,
      onOutput: () => {},
    });
  }

  /** Run one tool call and return what the model reads as its result. */
  async function toolResult(tool: string, args: unknown): Promise<string> {
    const result = await run({ tool, args }, { text: "Report" });
    runLog = result.full_log;
    expect(result.error).toBeUndefined();
    expect(result.response).toBe("Report");
    const message = requests[1].messages.at(-1);
    expect(message.role).toBe("tool");
    return typeof message.content === "string" ? message.content : message.content.map((c: any) => c.text).join("");
  }

  describe("a gateway tool called by its own name", () => {
    it.each(["runbooks.search", "ssh.execute_command"])("tells the model to call %s through gateway_call", async (name) => {
      const text = await toolResult(name, { query: "upload-api" });
      expect(text).toBe(
        `Tool ${name} not found\n\n` +
          `Use gateway_call: if "${name}" is a gateway tool, call it through gateway_call with this name as tool_name: ` +
          `gateway_call({ tool_name: "${name}", args: { ... } })`,
      );
      expect(received).toEqual([]);
      // The stored transcript has the same text.
      expect(fs.readFileSync(path.join(workDir, "session_export.jsonl"), "utf8")).toContain("Use gateway_call: ");
      // The run log shows pi's text without the hint.
      expect(runLog).toContain(`Tool ${name} not found`);
      expect(runLog).not.toContain("Use gateway_call: ");
    });

    it("leaves the error for a name without a dot as it is", async () => {
      expect(await toolResult("search", {})).toBe("Tool search not found");
    });
  });

  describe("a field next to args", () => {
    it("is refused with an error that names it, and nothing is sent", async () => {
      const text = await toolResult("gateway_call", {
        tool_name: "ssh.execute_command",
        args: { command: "uptime" },
        servers: ["media-01"],
      });
      expect(text).toBe(
        'Error: Misplaced field: gateway_call has no field "servers". This call was not sent. ' +
          "If it is a parameter of the tool, put it inside args: " +
          'gateway_call({ tool_name: "ssh.execute_command", args: { ..., "servers": ... } })',
      );
      expect(received).toEqual([]);
    });

    it("does not concern instance", async () => {
      const text = await toolResult("gateway_call", {
        tool_name: "ssh.execute_command",
        args: { command: "uptime", servers: ["media-01"] },
        instance: "media-servers",
      });
      expect(text).toBe("stub answer");
      expect(received).toEqual([
        { name: "ssh.execute_command", arguments: { command: "uptime", servers: ["media-01"] }, instance: "media-servers" },
      ]);
    });
  });

  describe("gateway_call in a script", () => {
    it.each([
      ["positional", 'gateway_call("ssh.execute_command", { command: "uptime" }, "media-servers")'],
      ["object", 'gateway_call({ tool_name: "ssh.execute_command", args: { command: "uptime" }, instance: "media-servers" })'],
    ])("sends the same request in the %s form", async (_form, call) => {
      expect(await toolResult("execute_script", { code: `return await ${call};` })).toBe("stub answer");
      expect(received).toEqual([
        { name: "ssh.execute_command", arguments: { command: "uptime" }, instance: "media-servers" },
      ]);
    });

    it("is described in the system prompt with both forms and await", async () => {
      await run({ text: "Report" });
      const prompt = JSON.stringify(requests[0].messages[0]);
      expect(prompt).toContain(
        "In a script, gateway_call({ tool_name, args, instance }) and gateway_call(tool_name, args, instance) both work.",
      );
      expect(prompt).toContain("Always await the calls");
      // The guidelines of our tools are not in it, so a hint there does not help.
      expect(prompt).not.toContain("you are calling it wrong");
    });

    it("names await when the script does not wait for the call", async () => {
      const text = await toolResult("execute_script", { code: 'const r = gateway_call("ssh.get_server_info"); console.log(r);' });
      expect(text).toMatch(/^Error: Missing await: .*\(gateway_call\).*Put await before the call/);
      expect(text).toContain("--- Console Output ---\n[object Promise]");
    });
  });

  describe("a run that ends with <think> text", () => {
    it.each([
      ["closed", "<think>\nSearch the runbooks first.\n</think>\n"],
      ["never closed", "<think>\nSearch the runbooks first."],
    ])("is an error when nothing else is left (block %s)", async (_name, text) => {
      const result = await run({ text });
      expect(result.error).toBe(
        "No report: nothing is left to show as the result after removing the model's <think> text.",
      );
      expect(result.response).toBe("");
    });

    it("is an error when the last message is empty and the earlier text holds only thoughts", async () => {
      const result = await run({ text: "<think>Look at the disk.</think>", tool: "list_tool_types" }, { text: "" });
      expect(result.error).toContain("No report: ");
      expect(result.response).toBe("");
    });

    it("keeps the report after the block", async () => {
      const result = await run({ text: "<think>\nIt is the disk.\n</think>\n\nThe disk is full." });
      expect(result.error).toBeUndefined();
      expect(result.response).toBe("The disk is full.");
    });

    it.each(["The disk is full.", "The log contains <think> as text."])("leaves an answer without a leading block alone: %s", async (text) => {
      const result = await run({ text });
      expect(result.error).toBeUndefined();
      expect(result.response).toBe(text);
    });
  });
});
