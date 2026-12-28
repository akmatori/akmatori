import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { ScriptExecutor, type ScriptExecutorOptions, detectCommonMistakes } from "../src/script-executor.js";
import { GatewayClient, type CallResult } from "../src/gateway-client.js";
import * as fs from "node:fs";
import * as http from "node:http";
import type { AddressInfo } from "node:net";
import * as path from "node:path";
import * as os from "node:os";

// ---------------------------------------------------------------------------
// Mock GatewayClient
// ---------------------------------------------------------------------------

function createMockClient(overrides?: Partial<GatewayClient>): GatewayClient {
  return {
    call: vi.fn(async (_toolName: string, _args?: Record<string, unknown>, _instance?: string) => ({
      data: { status: "ok", result: "mock-result" },
    } as CallResult)),
    listToolsByType: vi.fn(async () => ({
      tools: [
        { name: "ssh.execute_command", description: "Execute SSH", instances: ["prod-ssh"] },
      ],
    })),
    getToolDetail: vi.fn(async () => ({
      name: "ssh.execute_command",
      description: "Execute SSH command",
      input_schema: { command: { type: "string" } },
      instances: [{ id: 1, logical_name: "prod-ssh", name: "Production SSH" }],
    })),
    ...overrides,
  } as unknown as GatewayClient;
}

// ---------------------------------------------------------------------------
// Test helpers
// ---------------------------------------------------------------------------

let tmpDir: string;

function createExecutor(
  clientOverrides?: Partial<GatewayClient>,
  opts?: Partial<ScriptExecutorOptions>,
): { executor: ScriptExecutor; client: GatewayClient } {
  const client = createMockClient(clientOverrides);
  const executor = new ScriptExecutor({
    client,
    workDir: tmpDir,
    ...opts,
  });
  return { executor, client };
}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

describe("ScriptExecutor", () => {
  beforeEach(() => {
    tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), "script-exec-test-"));
  });

  afterEach(() => {
    fs.rmSync(tmpDir, { recursive: true, force: true });
  });

  describe("detectCommonMistakes", () => {
    it("should reject require('fs')", async () => {
      const { executor } = createExecutor();
      await expect(
        executor.execute('const fs = require("fs"); return fs.readFileSync("/tmp/test");'),
      ).rejects.toThrow("require() is not available in the sandbox");
    });

    it("should reject require('http')", async () => {
      const { executor } = createExecutor();
      await expect(
        executor.execute('const http = require("http");'),
      ).rejects.toThrow("require() is not available in the sandbox");
    });

    it("should reject import statements", async () => {
      const { executor } = createExecutor();
      await expect(
        executor.execute('import fs from "fs";\nreturn fs.readFileSync("/tmp/test");'),
      ).rejects.toThrow("import statements are not available in the sandbox");
    });

    it("should not flag comments containing import", async () => {
      const { executor } = createExecutor();
      const result = await executor.execute('// import fs from "fs"\nreturn 42;');
      expect(result.output).toBe("42");
    });

    it("should not flag valid code without require/import", async () => {
      const { executor } = createExecutor();
      // This will fail because test.txt doesn't exist, but it should be a runtime error, not a pre-flight error
      await expect(
        executor.execute('const data = fs.readFileSync("test.txt"); return "ok";'),
      ).rejects.toThrow("Script execution error: ENOENT");
    });

    it("should return null for valid code (unit test)", () => {
      expect(detectCommonMistakes('const x = await gateway_call("ssh.execute_command", {}); return x;')).toBeNull();
      expect(detectCommonMistakes('fs.readFileSync("test.txt")')).toBeNull();
    });

    it("should detect require with single quotes", () => {
      expect(detectCommonMistakes("const fs = require('fs');")).toContain("require() is not available");
    });

    it("should detect import default syntax", () => {
      expect(detectCommonMistakes('import fs from "fs";')).toContain("import statements are not available");
    });

    it("should detect import named syntax", () => {
      expect(detectCommonMistakes('import { readFileSync } from "fs";')).toContain("import statements are not available");
    });
  });

  describe("basic script execution", () => {
    it("should execute simple return value", async () => {
      const { executor } = createExecutor();
      const result = await executor.execute('return 42');
      expect(result.output).toBe("42");
    });

    it("should execute and return string", async () => {
      const { executor } = createExecutor();
      const result = await executor.execute('return "hello world"');
      expect(result.output).toBe("hello world");
    });

    it("should return JSON for object return values", async () => {
      const { executor } = createExecutor();
      const result = await executor.execute('return { a: 1, b: "two" }');
      const parsed = JSON.parse(result.output);
      expect(parsed.a).toBe(1);
      expect(parsed.b).toBe("two");
    });

    it("should capture console.log output when no return value", async () => {
      const { executor } = createExecutor();
      const result = await executor.execute('console.log("line 1"); console.log("line 2");');
      expect(result.output).toBe("line 1\nline 2");
      expect(result.logs).toEqual(["line 1", "line 2"]);
    });

    it("should capture console.warn and console.error", async () => {
      const { executor } = createExecutor();
      const result = await executor.execute('console.warn("warning"); console.error("error");');
      expect(result.logs).toEqual(["[warn] warning", "[error] error"]);
    });

    it("should return '(no output)' for empty scripts", async () => {
      const { executor } = createExecutor();
      const result = await executor.execute('const x = 1;');
      expect(result.output).toBe("(no output)");
    });

    it("should support top-level await", async () => {
      const { executor } = createExecutor();
      const result = await executor.execute('const x = await Promise.resolve(99); return x;');
      expect(result.output).toBe("99");
    });
  });

  describe("gateway_call within script", () => {
    it("should call gateway_call and return result", async () => {
      const { executor, client } = createExecutor({
        call: vi.fn(async () => ({ data: { uptime: "42 days" } })) as any,
      });

      const result = await executor.execute(
        'const r = await gateway_call("ssh.execute_command", { command: "uptime" }, "prod-ssh"); return r;',
      );

      expect(client.call).toHaveBeenCalledWith(
        "ssh.execute_command",
        { command: "uptime" },
        "prod-ssh",
        expect.any(AbortSignal),
      );
      const parsed = JSON.parse(result.output);
      expect(parsed.uptime).toBe("42 days");
    });

    it("should call gateway_call without instance", async () => {
      const { executor, client } = createExecutor();

      await executor.execute(
        'await gateway_call("zabbix.get_problems", { severity_min: 3 });',
      );

      expect(client.call).toHaveBeenCalledWith(
        "zabbix.get_problems",
        { severity_min: 3 },
        undefined,
        expect.any(AbortSignal),
      );
    });

    it("should handle multiple gateway_call invocations", async () => {
      let callCount = 0;
      const { executor, client } = createExecutor({
        call: vi.fn(async (name: string) => {
          callCount++;
          return { data: { call: callCount, tool: name } };
        }) as any,
      });

      const result = await executor.execute(`
        const r1 = await gateway_call("ssh.execute_command", { command: "uptime" });
        const r2 = await gateway_call("zabbix.get_problems", { severity_min: 3 });
        return [r1, r2];
      `);

      expect(client.call).toHaveBeenCalledTimes(2);
      const parsed = JSON.parse(result.output);
      expect(parsed).toHaveLength(2);
      expect(parsed[0].call).toBe(1);
      expect(parsed[1].call).toBe(2);
    });
  });

  describe("forms of gateway_call", () => {
    it.each([
      ['gateway_call("a.b", { x: 1 }, "prod")', { x: 1 }, "prod"],
      ['gateway_call({ tool_name: "a.b", args: { x: 1 }, instance: "prod" })', { x: 1 }, "prod"],
      ['gateway_call("a.b")', {}, undefined],
      ['gateway_call({ tool_name: "a.b" })', {}, undefined],
      ['gateway_call("a.b", null, null)', {}, undefined],
      ['gateway_call({ tool_name: "a.b", args: null, instance: null })', {}, undefined],
    ])("accepts %s", async (call, args, instance) => {
      const { executor, client } = createExecutor();
      await executor.execute(`return await ${call};`);
      expect(client.call).toHaveBeenCalledTimes(1);
      expect(client.call).toHaveBeenCalledWith("a.b", args, instance, expect.any(AbortSignal));
    });

    const right = 'This call was not sent. Write await gateway_call("ssh.execute_command", { command: "uptime" }, "prod-ssh") or ' +
      'await gateway_call({ tool_name: "ssh.execute_command", args: { command: "uptime" }, instance: "prod-ssh" })';
    const noName = `Invalid gateway_call: the first argument must be the tool name or an object with tool_name. ${right}`;
    it.each([
      ["gateway_call()", noName],
      ["gateway_call(42)", noName],
      ['gateway_call(["a.b"])', noName],
      ['gateway_call({ command: "uptime" })', noName],
      ['gateway_call("a.b", "uptime")', `Invalid gateway_call: args must be an object. ${right}`],
      ['gateway_call({ tool_name: "a.b", args: ["uptime"] })', `Invalid gateway_call: args must be an object. ${right}`],
      ['gateway_call("a.b", {}, { servers: ["web-01"] })', `Invalid gateway_call: instance must be a string. ${right}`],
      ['gateway_call("a.b", {}, "prod", ["web-01"])', `Invalid gateway_call: there are more than three arguments. ${right}`],
      ['gateway_call({ tool_name: "a.b" }, { command: "uptime" })', `Invalid gateway_call: the object must be the only argument. ${right}`],
      [
        'gateway_call({ tool_name: "a.b", args: {}, servers: ["web-01"], user: "root" })',
        'Misplaced field: gateway_call has no field "servers", "user". This call was not sent. ' +
          'If it is a parameter of the tool, put it inside args: gateway_call({ tool_name: "a.b", args: { ..., "servers": ..., "user": ... } })',
      ],
    ])("refuses %s, with and without await, and sends nothing", async (call, message) => {
      const { executor, client } = createExecutor();
      await expect(executor.execute(`return await ${call};`)).rejects.toThrow(`Script execution error: ${message}`);
      await expect(executor.execute(`${call}; return "done";`)).rejects.toThrow(`Script execution error: ${message}`);
      expect(client.call).not.toHaveBeenCalled();
    });
  });

  describe("calls that are still running when the script ends", () => {
    const FUNCTIONS = ["gateway_call", "list_tools_for_tool_type", "list_tool_types", "get_tool_detail"];

    /** Answers after `delays[n]` ms; without a delay only the abort ends the call. */
    function createSlowExecutor(...delays: number[]) {
      let started = 0;
      const slow = (signal?: AbortSignal) =>
        new Promise<any>((resolve, reject) => {
          const delay = delays[started++];
          if (delay !== undefined) setTimeout(() => resolve({ data: "answer" }), delay);
          signal?.addEventListener("abort", () => reject(new Error("Request aborted")), { once: true });
        });
      return createExecutor({
        call: vi.fn((_name: string, _args?: unknown, _instance?: string, signal?: AbortSignal) => slow(signal)) as any,
        listToolsByType: vi.fn((_type: string, signal?: AbortSignal) => slow(signal)) as any,
        listToolTypes: vi.fn((signal?: AbortSignal) => slow(signal)) as any,
        getToolDetail: vi.fn((_name: string, signal?: AbortSignal) => slow(signal)) as any,
      }).executor;
    }

    let unhandled: unknown[];
    const onUnhandled = (err: unknown) => unhandled.push(err);
    beforeEach(() => {
      unhandled = [];
      process.on("unhandledRejection", onUnhandled);
    });
    afterEach(async () => {
      await new Promise<void>((resolve) => setImmediate(resolve));
      process.off("unhandledRejection", onUnhandled);
      expect(unhandled).toEqual([]);
    });

    const missingAwait = (count: number, names: string) =>
      `Missing await: the script ended without waiting for ${count} call(s) that were still running (${names}), so the results are lost. ` +
      'Put await before the call, for example: const result = await gateway_call("ssh.execute_command", { command: "uptime" }, "prod-ssh"). ' +
      "For several calls use await Promise.all([...]). " +
      "The requests were stopped, and each may or may not have reached the gateway: " +
      "if a call changes something, check the current state before you repeat it.";
    const stillRunning = (count: number) =>
      `Still running: ${count} call(s) had not finished when the script ended. The requests were stopped, ` +
      "and each may or may not have reached the gateway. To get a result, await the call before the script ends.";

    describe.each(FUNCTIONS)("%s", (fn) => {
      it.each([
        ["not used", `${fn}("a.b");`, ""],
        ["printed", `const r = ${fn}("a.b"); console.log(r);`, "\n\n--- Console Output ---\n[object Promise]"],
        ["returned in an array", `return [${fn}("a.b")];`, "\n\n--- Return Value ---\n[\n  {}\n]"],
        ["used as a result", `const r = ${fn}("a.b"); r.results.map(String);`,
          "\nThe script also failed: Cannot read properties of undefined (reading 'map')"],
      ])("is an error that names await when the call is %s", async (_name, code, rest) => {
        const error: Error = await createSlowExecutor().execute(code).then(() => { throw new Error("no error"); }, (err) => err);
        expect(error.message).toBe(missingAwait(1, fn) + rest);
      });

      it.each([
        ["await", `const r = await ${fn}("a.b"); return typeof r;`],
        ["return", `return ${fn}("a.b");`],
        ["Promise.all", `const r = await Promise.all([${fn}("a.b"), ${fn}("c.d")]); return typeof r;`],
        [".then", `return ${fn}("a.b").then((r) => typeof r);`],
        [".catch", `return ${fn}("a.b").catch(() => "failed");`],
        [".finally", `await ${fn}("a.b").finally(() => {}); return "done";`],
      ])("is no error with %s", async (_name, code) => {
        const result = await createSlowExecutor(1, 5).execute(code);
        expect(result.note).toBeUndefined();
      });

      it.each([
        ["a race with a slower second call", `await Promise.race([${fn}("a.b"), ${fn}("c.d")]); return "done";`],
        ["Promise.all", `await ${fn}("a.b"); Promise.all([${fn}("c.d")]); return "done";`],
        [".then", `await ${fn}("a.b"); ${fn}("c.d").then((r) => console.log(r)); return "done";`],
        [".catch", `await ${fn}("a.b"); ${fn}("c.d").catch(() => {}); return "done";`],
        ["an async callback", `await ${fn}("a.b"); ["c.d"].forEach(async (n) => { await ${fn}(n); }); return "done";`],
      ])("is only a note when it is still running after %s", async (_name, code) => {
        const result = await createSlowExecutor(1).execute(code);
        expect(result.output).toBe("done");
        expect(result.note).toBe(stillRunning(1));
      });
    });

    it("does not send a call on which nothing waits when the script ends right after it", async () => {
      // An open keep-alive connection from the first call could take the second
      // request at once.
      const received: string[] = [];
      const server = http.createServer((req, res) => {
        let body = "";
        req.on("data", (chunk) => (body += chunk));
        req.on("end", () => {
          const rpc = JSON.parse(body);
          received.push(rpc.params.name);
          res.end(JSON.stringify({ jsonrpc: "2.0", id: rpc.id, result: { content: [{ type: "text", text: '"ok"' }] } }));
        });
      });
      await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
      try {
        const client = new GatewayClient({
          gatewayUrl: `http://127.0.0.1:${(server.address() as AddressInfo).port}`,
          incidentId: "test",
          workDir: tmpDir,
        });
        const executor = new ScriptExecutor({ client, workDir: tmpDir });
        await expect(
          executor.execute('await gateway_call("first.call"); await new Promise((r) => setTimeout(r, 20)); gateway_call("second.call");'),
        ).rejects.toThrow("Missing await: ");
        await new Promise((resolve) => setTimeout(resolve, 100));
        expect(received).toEqual(["first.call"]);
      } finally {
        server.closeAllConnections();
        await new Promise((resolve) => server.close(resolve));
      }
    });

    it("counts the calls and names each function once", async () => {
      const code = 'console.log("before"); gateway_call("a.b"); gateway_call("c.d"); list_tool_types(); return { ok: 1 };';
      await expect(createSlowExecutor().execute(code)).rejects.toThrow(
        missingAwait(3, "gateway_call, list_tool_types") + '\n\n--- Return Value ---\n{\n  "ok": 1\n}\n\n--- Console Output ---\nbefore',
      );
    });

    it("names a failed call and the calls that something waited for in the same error", async () => {
      const { executor } = createExecutor({
        call: vi.fn((name: string) =>
          name === "bad.call" ? Promise.reject(new Error("Tool not found: bad.call")) : new Promise(() => {}),
        ) as any,
      });
      const code = 'gateway_call("bad.call"); gateway_call("a.b"); gateway_call("c.d").then(() => {}); return "done";';
      const error = await executor.execute(code).then(() => undefined, (err) => err);
      expect(error.message).toBe(
        `${missingAwait(1, "gateway_call")}\nAnother call without await failed: Tool not found: bad.call` +
          "\n\n--- Return Value ---\ndone",
      );
      expect(error.note).toBe(stillRunning(1));
    });

    it("adds the note to the error of a script that fails", async () => {
      const code = 'gateway_call("a.b").then(() => {}); throw new Error("custom error");';
      const error = await createSlowExecutor().execute(code).then(() => undefined, (err) => err);
      expect(error.message).toBe("Script execution error: custom error");
      expect(error.note).toBe(stillRunning(1));
    });

    it("reports a call without await that failed before the end", async () => {
      const { executor } = createExecutor({ call: vi.fn(async () => { throw new Error("Tool not found: a.b"); }) as any });
      await expect(
        executor.execute('gateway_call("a.b"); await new Promise((resolve) => setTimeout(resolve, 10)); return "done";'),
      ).rejects.toThrow("Script execution error: Tool not found: a.b");
    });

    it("leaves a call without await that finished before the end alone", async () => {
      const { executor } = createExecutor();
      const result = await executor.execute(
        'gateway_call("a.b"); await new Promise((resolve) => setTimeout(resolve, 10)); return "done";',
      );
      expect(result).toEqual({ output: "done", logs: [] });
    });

    it("keeps the abort error", async () => {
      const controller = new AbortController();
      setTimeout(() => controller.abort(), 20);
      const { executor } = createExecutor({ call: vi.fn(() => new Promise<any>(() => {})) as any });
      const run = executor.execute('gateway_call("a.b"); await gateway_call("c.d");', controller.signal);
      await expect(run).rejects.toThrow(/^Script execution aborted$/);
    });

    it("keeps the timeout error", async () => {
      const { executor } = createExecutor({ call: vi.fn(() => new Promise<any>(() => {})) as any }, { timeoutMs: 50 });
      await expect(executor.execute('gateway_call("a.b"); await new Promise(() => {});')).rejects.toThrow(/^Script execution timed out$/);
    });
  });

  describe("list_tools_for_tool_type and get_tool_detail within script", () => {
    it("should call list_tools_for_tool_type", async () => {
      const { executor, client } = createExecutor();

      const result = await executor.execute(
        'const tools = await list_tools_for_tool_type("ssh"); return tools;',
      );

      expect(client.listToolsByType).toHaveBeenCalledWith("ssh", expect.any(AbortSignal));
      const parsed = JSON.parse(result.output);
      expect(parsed.tools).toHaveLength(1);
      expect(parsed.tools[0].name).toBe("ssh.execute_command");
    });

    it("should call get_tool_detail", async () => {
      const { executor, client } = createExecutor();

      const result = await executor.execute(
        'const detail = await get_tool_detail("ssh.execute_command"); return detail;',
      );

      expect(client.getToolDetail).toHaveBeenCalledWith("ssh.execute_command", expect.any(AbortSignal));
      const parsed = JSON.parse(result.output);
      expect(parsed.name).toBe("ssh.execute_command");
    });
  });

  describe("scoped filesystem access", () => {
    it("should write and read files within workDir", async () => {
      const { executor } = createExecutor();

      const result = await executor.execute(`
        fs.writeFileSync("test-output.txt", "hello from script");
        return fs.readFileSync("test-output.txt");
      `);

      expect(result.output).toBe("hello from script");
      // Verify file actually exists on disk
      expect(fs.existsSync(path.join(tmpDir, "test-output.txt"))).toBe(true);
    });

    it("should support existsSync", async () => {
      const { executor } = createExecutor();
      fs.writeFileSync(path.join(tmpDir, "existing.txt"), "data");

      const result = await executor.execute(`
        return { exists: fs.existsSync("existing.txt"), missing: fs.existsSync("nope.txt") };
      `);

      const parsed = JSON.parse(result.output);
      expect(parsed.exists).toBe(true);
      expect(parsed.missing).toBe(false);
    });

    it("should support readdirSync", async () => {
      const { executor } = createExecutor();
      fs.writeFileSync(path.join(tmpDir, "a.txt"), "a");
      fs.writeFileSync(path.join(tmpDir, "b.txt"), "b");

      const result = await executor.execute('return fs.readdirSync(".");');
      const parsed = JSON.parse(result.output);
      expect(parsed).toContain("a.txt");
      expect(parsed).toContain("b.txt");
    });

    it("should support mkdirSync with recursive", async () => {
      const { executor } = createExecutor();

      await executor.execute('fs.mkdirSync("sub/dir", { recursive: true });');
      expect(fs.existsSync(path.join(tmpDir, "sub/dir"))).toBe(true);
    });

    it("should auto-create parent directories for writeFileSync", async () => {
      const { executor } = createExecutor();

      await executor.execute('fs.writeFileSync("deep/nested/file.txt", "deep data");');
      expect(fs.readFileSync(path.join(tmpDir, "deep/nested/file.txt"), "utf-8")).toBe("deep data");
    });

    it("should deny access outside workDir", async () => {
      const { executor } = createExecutor();

      await expect(
        executor.execute('fs.readFileSync("../../etc/passwd");'),
      ).rejects.toThrow("outside workspace");
    });

    it("should deny absolute paths outside workDir", async () => {
      const { executor } = createExecutor();

      await expect(
        executor.execute('fs.readFileSync("/etc/passwd");'),
      ).rejects.toThrow("outside workspace");
    });
  });

  describe("abort signal handling", () => {
    it("should reject immediately for pre-aborted signal without running script", async () => {
      const { executor } = createExecutor();
      const controller = new AbortController();
      controller.abort();

      await expect(
        executor.execute('fs.writeFileSync("should-not-exist.txt", "bad");', controller.signal),
      ).rejects.toThrow("Script execution aborted");

      // Verify no file was written — script body should not have executed
      expect(fs.existsSync(path.join(tmpDir, "should-not-exist.txt"))).toBe(false);
    });

    it("should classify standard AbortError as abort, not generic error", async () => {
      const { executor } = createExecutor({
        call: vi.fn(async (_name: string, _args?: Record<string, unknown>, _inst?: string, signal?: AbortSignal) => {
          // Simulate a long call that gets aborted by external signal
          return new Promise<any>((_resolve, reject) => {
            signal?.addEventListener("abort", () => {
              const err = new DOMException("The operation was aborted", "AbortError");
              reject(err);
            }, { once: true });
          });
        }) as any,
      });

      const controller = new AbortController();
      // Abort externally after a short delay
      setTimeout(() => controller.abort(), 50);

      await expect(
        executor.execute(
          'await gateway_call("ssh.execute_command", { command: "sleep 99" });',
          controller.signal,
        ),
      ).rejects.toThrow("Script execution aborted");
    }, 10_000);

    it("should classify custom abort reasons as abort, not generic error", async () => {
      const { executor } = createExecutor({
        call: vi.fn(async () => {
          return new Promise<any>((resolve) => {
            // Never resolves — will be aborted externally
            setTimeout(resolve, 60_000);
          });
        }) as any,
      });

      const controller = new AbortController();
      // Abort with a custom string reason after a short delay
      setTimeout(() => controller.abort("user cancelled"), 50);

      await expect(
        executor.execute('await gateway_call("ssh.execute_command", { command: "sleep 99" });', controller.signal),
      ).rejects.toThrow("Script execution aborted");
    }, 10_000);
  });

  describe("timeout enforcement", () => {
    it("should timeout long-running scripts", async () => {
      const { executor } = createExecutor({}, { timeoutMs: 200 });

      await expect(
        executor.execute('await new Promise(resolve => setTimeout(resolve, 5000)); return "done";'),
      ).rejects.toThrow("timed out");
    }, 10_000);

    it("should not crash with unhandled rejection when script fire-and-forgets gateway_call and finishes", async () => {
      // Reproduces the agent-worker crash: a script invokes gateway_call(...)
      // without awaiting, returns a value, then controller.abort() in the finally
      // block aborts the in-flight RPC. The orphaned __gw_call promise rejected
      // and became an unhandled rejection that crashed Node 22.
      let resolveGateway!: () => void;
      const gatewayCallStarted = new Promise<void>((r) => { resolveGateway = r; });

      const { executor } = createExecutor({
        call: vi.fn((_toolName: string, _args?: Record<string, unknown>, _instance?: string, signal?: AbortSignal) =>
          new Promise<CallResult>((_resolve, reject) => {
            resolveGateway();
            signal?.addEventListener("abort", () => reject(new Error("Request aborted")), { once: true });
          })
        ) as any,
      });

      const unhandledErrors: unknown[] = [];
      const handler = (err: unknown) => unhandledErrors.push(err);
      process.on("unhandledRejection", handler);

      try {
        const execution = executor.execute(
          // Note: no `await` — fire-and-forget. Script returns immediately.
          'gateway_call("ssh.execute_command", { command: "uptime" }); return "done";',
        );

        await gatewayCallStarted;

        // Script returns "done"; controller.abort() in finally aborts the orphaned
        // gateway_call. The missing await is an error for the model, not a crash.
        await expect(execution).rejects.toThrow("Missing await: ");

        await new Promise<void>((resolve) => setImmediate(resolve));

        expect(unhandledErrors).toHaveLength(0);
      } finally {
        process.off("unhandledRejection", handler);
      }
    }, 10_000);

    it("should not crash with unhandled rejection when timeout fires during in-flight gateway_call", async () => {
      // Reproduce the crash: script awaits a gateway_call that never settles,
      // timeout fires, controller.abort() fires the in-flight request's abort
      // listener which calls reject() on a promise nobody is awaiting anymore.
      // Without the result.catch(() => {}) fix, this causes an unhandled rejection
      // that crashes Node.js 22.
      let resolveGateway!: () => void;
      const gatewayCallStarted = new Promise<void>((r) => { resolveGateway = r; });

      const { executor } = createExecutor({
        call: vi.fn((_toolName: string, _args?: Record<string, unknown>, _instance?: string, signal?: AbortSignal) =>
          new Promise<CallResult>((_resolve, reject) => {
            resolveGateway(); // notify that the gateway call has started
            signal?.addEventListener("abort", () => reject(new Error("Request aborted")), { once: true });
          })
        ) as any,
      }, { timeoutMs: 200 });

      const unhandledErrors: Error[] = [];
      const handler = (err: Error) => unhandledErrors.push(err);
      process.on("unhandledRejection", handler);

      try {
        // Script starts a gateway_call that will never resolve (only aborted on timeout)
        const execution = executor.execute(
          'await gateway_call("ssh.execute_command", { command: "uptime" }); return "done";',
        );

        // Wait for the gateway call to actually start before proceeding
        await gatewayCallStarted;

        // Execution should reject with timeout, not crash the process
        await expect(execution).rejects.toThrow("timed out");

        // Give microtasks a chance to fire any lingering rejections
        await new Promise<void>((resolve) => setImmediate(resolve));

        expect(unhandledErrors).toHaveLength(0);
      } finally {
        process.off("unhandledRejection", handler);
      }
    }, 10_000);
  });

  describe("error handling", () => {
    it("should throw on syntax errors", async () => {
      const { executor } = createExecutor();

      await expect(
        executor.execute('return {{{'),
      ).rejects.toThrow("Script compilation error");
    });

    it("should clean up abort listener on compilation error", async () => {
      const { executor } = createExecutor();
      const controller = new AbortController();
      const signal = controller.signal;
      const removeSpy = vi.spyOn(signal, "removeEventListener");

      await expect(
        executor.execute('return {{{', signal),
      ).rejects.toThrow("Script compilation error");

      // Verify that removeEventListener was called to clean up the listener
      expect(removeSpy).toHaveBeenCalledWith("abort", expect.any(Function));
      removeSpy.mockRestore();
    });

    it("should throw on runtime errors", async () => {
      const { executor } = createExecutor();

      await expect(
        executor.execute('throw new Error("custom error");'),
      ).rejects.toThrow("Script execution error: custom error");
    });

    it("should throw on gateway_call errors within script", async () => {
      const { executor } = createExecutor({
        call: vi.fn(async () => { throw new Error("Connection refused"); }) as any,
      });

      await expect(
        executor.execute('await gateway_call("ssh.execute_command", { command: "uptime" });'),
      ).rejects.toThrow("Connection refused");
    });

    it("should propagate undefined variable errors", async () => {
      const { executor } = createExecutor();

      await expect(
        executor.execute('return undefinedVariable.foo;'),
      ).rejects.toThrow("Script execution error");
    });
  });

  describe("return value vs console output", () => {
    it("should prefer return value over console output", async () => {
      const { executor } = createExecutor();

      const result = await executor.execute(`
        console.log("log line");
        return "return value";
      `);

      expect(result.output).toBe("return value");
      expect(result.logs).toEqual(["log line"]);
    });

    it("should return array values as JSON", async () => {
      const { executor } = createExecutor();

      const result = await executor.execute('return [1, 2, 3];');
      expect(JSON.parse(result.output)).toEqual([1, 2, 3]);
    });

    it("should handle null return", async () => {
      const { executor } = createExecutor();

      const result = await executor.execute('console.log("only log"); return null;');
      // null return → falls through to logs
      expect(result.output).toBe("only log");
    });
  });
});
