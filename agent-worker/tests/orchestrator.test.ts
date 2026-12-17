import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { Orchestrator, type OrchestratorConfig } from "../src/orchestrator.js";
import type { WebSocketMessage, ProxyConfig } from "../src/types.js";

// ---------------------------------------------------------------------------
// Mock the pi-mono SDK modules (same as agent-runner tests)
// ---------------------------------------------------------------------------

function createMockSession() {
  const subscribers: Array<(event: any) => void> = [];
  return {
    sessionId: "mock-session-456",
    subscribe: vi.fn((listener: (event: any) => void) => {
      subscribers.push(listener);
      return () => {
        const idx = subscribers.indexOf(listener);
        if (idx >= 0) subscribers.splice(idx, 1);
      };
    }),
    prompt: vi.fn(async (_text: string) => {
      for (const sub of subscribers) {
        sub({
          type: "message_update",
          message: {},
          assistantMessageEvent: {
            type: "text_delta",
            contentIndex: 0,
            delta: "Done.",
            partial: {},
          },
        });
      }
      for (const sub of subscribers) {
        sub({
          type: "turn_end",
          message: {
            role: "assistant",
            usage: { totalTokens: 500, input: 300, output: 200 },
          },
          toolResults: [],
        });
      }
    }),
    abort: vi.fn(),
    messages: [{ role: "assistant", stopReason: "stop", content: [{ type: "text", text: "Done." }] }],
    _subscribers: subscribers,
  };
}

let mockSession = createMockSession();

vi.mock("@earendil-works/pi-coding-agent", () => ({
  createAgentSession: vi.fn(async () => ({
    session: mockSession,
  })),
  ModelRuntime: {
    create: vi.fn(async () => {
      // getAuth/registerProvider mirror the real runtime: auth resolves only
      // for providers in the registry, so a non-built-in provider must be
      // registered before its stored key becomes usable.
      const registered = new Set<string>();
      return {
        setRuntimeApiKey: vi.fn(async () => {}),
        registerProvider: vi.fn((id: string) => registered.add(id)),
        getAuth: vi.fn(async (model: any) =>
          model?.provider === "custom" && !registered.has("custom")
            ? undefined
            : { auth: { apiKey: "resolved" } },
        ),
      };
    }),
  },
  SessionManager: {
    inMemory: vi.fn(() => ({
      newSession: vi.fn(),
      getSessionId: vi.fn(() => "mock-session-456"),
    })),
    create: vi.fn(() => ({
      newSession: vi.fn(),
      getSessionId: vi.fn(() => "mock-session-456"),
      getSessionFile: vi.fn(() => undefined),
    })),
    continueRecent: vi.fn(() => ({
      newSession: vi.fn(),
      getSessionId: vi.fn(() => "mock-session-456"),
      getSessionFile: vi.fn(() => undefined),
    })),
  },
  SettingsManager: {
    inMemory: vi.fn(() => ({})),
  },
  DefaultResourceLoader: vi.fn().mockImplementation(function () {
    return {
      reload: vi.fn(async () => {}),
      getSkills: vi.fn(() => ({ skills: [], diagnostics: [] })),
      getPrompts: vi.fn(() => ({ prompts: [], diagnostics: [] })),
      getThemes: vi.fn(() => ({ themes: [], diagnostics: [] })),
      getExtensions: vi.fn(() => ({})),
      getAgentsFiles: vi.fn(() => ({ agentsFiles: [] })),
      getSystemPrompt: vi.fn(() => undefined),
      getAppendSystemPrompt: vi.fn(() => []),
      getPathMetadata: vi.fn(() => new Map()),
      extendResources: vi.fn(),
    };
  }),
  createBashToolDefinition: vi.fn((_cwd: string, _opts?: any) => ({
    name: "bash",
    label: "Bash",
    description: "Execute bash commands",
    parameters: {},
    execute: vi.fn(),
    _spawnHookOpts: _opts,
  })),
  defineTool: vi.fn((tool: any) => tool),
  getAgentDir: vi.fn(() => "/tmp/mock-agent-dir"),
}));

const completeMock = vi.fn();

vi.mock("@earendil-works/pi-ai/providers/all", () => ({
  getBuiltinModel: vi.fn(() => ({
    id: "o4-mini",
    name: "o4-mini",
    api: "openai-responses",
    provider: "openai",
  })),
}));

vi.mock("@earendil-works/pi-ai/compat", () => ({
  complete: (...args: unknown[]) => completeMock(...args),
}));

function makeAssistantText(text: string) {
  return {
    role: "assistant" as const,
    content: [{ type: "text" as const, text }],
    api: "openai-responses" as const,
    provider: "openai" as const,
    model: "o4-mini",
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


// ---------------------------------------------------------------------------
// Mock WebSocket server for the WebSocketClient
// ---------------------------------------------------------------------------

import { WebSocketServer, WebSocket as WsWebSocket } from "ws";

let wss: WebSocketServer;
let serverPort: number;
let serverConnections: WsWebSocket[] = [];
let allServerMessages: WebSocketMessage[] = [];

async function startMockServer(): Promise<number> {
  return new Promise((resolve) => {
    wss = new WebSocketServer({ port: 0 });
    wss.on("connection", (ws) => {
      serverConnections.push(ws);
      // Automatically collect all messages from the client
      ws.on("message", (data) => {
        try {
          allServerMessages.push(JSON.parse(data.toString()));
        } catch {
          // ignore parse errors
        }
      });
    });
    wss.on("listening", () => {
      const addr = wss.address();
      const port = typeof addr === "object" ? addr!.port : 0;
      resolve(port);
    });
  });
}

function closeMockServer(): Promise<void> {
  return new Promise((resolve) => {
    serverConnections.forEach((ws) => ws.close());
    serverConnections = [];
    if (wss) {
      wss.close(() => resolve());
    } else {
      resolve();
    }
  });
}

/** Send a message from the mock server to the orchestrator's WebSocket client. */
function sendFromServer(msg: WebSocketMessage): void {
  const data = JSON.stringify(msg);
  serverConnections.forEach((ws) => ws.send(data));
}

/**
 * Wait until allServerMessages contains at least `count` messages,
 * or until timeout.
 */
async function waitForMessages(count: number, timeoutMs = 5000): Promise<WebSocketMessage[]> {
  const start = Date.now();
  while (Date.now() - start < timeoutMs) {
    if (allServerMessages.length >= count) {
      // Small delay for any trailing messages
      await sleep(50);
      return [...allServerMessages];
    }
    await sleep(50);
  }
  return [...allServerMessages];
}

/**
 * Wait for at least one message matching a predicate.
 */
async function waitForMessage(
  predicate: (m: WebSocketMessage) => boolean,
  timeoutMs = 5000,
): Promise<WebSocketMessage | undefined> {
  const start = Date.now();
  while (Date.now() - start < timeoutMs) {
    const found = allServerMessages.find(predicate);
    if (found) return found;
    await sleep(50);
  }
  return allServerMessages.find(predicate);
}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

describe("Orchestrator", () => {
  let orchestrator: Orchestrator;
  let config: OrchestratorConfig;
  const logs: string[] = [];

  beforeEach(async () => {
    mockSession = createMockSession();

    // Reset mocks
    vi.clearAllMocks();
    logs.length = 0;
    allServerMessages = [];

    serverPort = await startMockServer();

    config = {
      apiWsUrl: `ws://127.0.0.1:${serverPort}`,
      mcpGatewayUrl: "http://mcp-gateway:8080",
      workspaceDir: "/tmp/test-workspaces",
      skillsDir: "/tmp/test-skills",
      logger: (msg: string) => logs.push(msg),
    };

    orchestrator = new Orchestrator(config);
  });

  afterEach(async () => {
    try {
      await orchestrator.stop();
    } catch {
      // ignore
    }
    await closeMockServer();
  });

  // -----------------------------------------------------------------------
  // Lifecycle
  // -----------------------------------------------------------------------

  describe("lifecycle", () => {
    it("should connect and send ready status on start", async () => {
      await orchestrator.start();
      expect(orchestrator.isConnected()).toBe(true);

      // Wait for the ready status message
      const statusMsg = await waitForMessage((m) => m.type === "status");
      expect(statusMsg).toBeDefined();
      expect(statusMsg!.data).toEqual({ status: "ready" });
    });

    it("should report isStopped false before stop", async () => {
      await orchestrator.start();
      expect(orchestrator.isStopped()).toBe(false);
    });

    it("should disconnect and report isStopped true after stop", async () => {
      await orchestrator.start();
      await orchestrator.stop();
      expect(orchestrator.isStopped()).toBe(true);
      expect(orchestrator.isConnected()).toBe(false);
    });

    it("should dispose runner on stop", async () => {
      await orchestrator.start();

      const runner = orchestrator.getRunner();
      const disposeSpy = vi.spyOn(runner, "dispose");

      await orchestrator.stop();
      expect(disposeSpy).toHaveBeenCalled();
    });
  });

  // -----------------------------------------------------------------------
  // Message routing: new_incident
  // -----------------------------------------------------------------------

  describe("new_incident routing", () => {
    it("should execute agent and send completion on new_incident", async () => {
      await orchestrator.start();

      // Wait for ready status first
      await waitForMessage((m) => m.type === "status");

      sendFromServer({
        type: "new_incident",
        incident_id: "incident-001",
        task: "Investigate high CPU usage",
        api_key: "sk-test-key",
        model: "o4-mini",
        thinking_level: "medium",
      });

      // Wait for the completion message
      const completedMsg = await waitForMessage(
        (m) => m.type === "agent_completed" && m.incident_id === "incident-001",
      );

      expect(completedMsg).toBeDefined();
      expect(completedMsg!.session_id).toBe("mock-session-456");
      expect(completedMsg!.tokens_used).toBe(500);
      expect(completedMsg!.execution_time_ms).toBeGreaterThan(0);

      // Should also have output messages
      const outputMsgs = allServerMessages.filter(
        (m) => m.type === "agent_output" && m.incident_id === "incident-001",
      );
      expect(outputMsgs.length).toBeGreaterThanOrEqual(1);
    });

    it("should send error when new_incident has no API key", async () => {
      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      sendFromServer({
        type: "new_incident",
        incident_id: "incident-002",
        task: "Some task",
        // No api_key
      });

      const errorMsg = await waitForMessage(
        (m) => m.type === "agent_error" && m.incident_id === "incident-002",
      );
      expect(errorMsg).toBeDefined();
      expect(errorMsg!.error).toContain("Missing LLM settings");
    });

    it("should log warning when new_incident has no incident_id", async () => {
      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      sendFromServer({
        type: "new_incident",
        task: "Some task",
        api_key: "sk-test",
        // No incident_id
      });

      await sleep(200);
      expect(logs.some((l) => l.includes("missing incident_id"))).toBe(true);
    });

    it("should reject new_incident with path-traversal incident_id", async () => {
      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      sendFromServer({
        type: "new_incident",
        incident_id: "../../../etc/passwd",
        task: "Some task",
        api_key: "sk-test",
        model: "gpt-4o",
      });

      await sleep(200);
      expect(logs.some((l) => l.includes("invalid incident_id"))).toBe(true);
      // Should NOT have executed (no completed or error message sent back)
      expect(mockSession.prompt).not.toHaveBeenCalled();
    });

    it("should reject new_incident with special characters in incident_id", async () => {
      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      sendFromServer({
        type: "new_incident",
        incident_id: "incident id with spaces",
        task: "Some task",
        api_key: "sk-test",
        model: "gpt-4o",
      });

      await sleep(200);
      expect(logs.some((l) => l.includes("invalid incident_id"))).toBe(true);
      expect(mockSession.prompt).not.toHaveBeenCalled();
    });

    it("should stream output back through WebSocket during execution", async () => {
      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      sendFromServer({
        type: "new_incident",
        incident_id: "incident-003",
        task: "Test streaming",
        api_key: "sk-test-key",
        model: "o4-mini",
      });

      // Wait for completion
      await waitForMessage(
        (m) => m.type === "agent_completed" && m.incident_id === "incident-003",
      );

      const outputMsgs = allServerMessages.filter(
        (m) => m.type === "agent_output" && m.incident_id === "incident-003",
      );

      // The mock session emits a text_delta "Done.", which should be streamed
      expect(outputMsgs.length).toBeGreaterThanOrEqual(1);
      expect(outputMsgs.some((m) => m.output === "Done.")).toBe(true);
    });

    it("should use workspace dir with incident ID", async () => {
      const { createAgentSession } = await import("@earendil-works/pi-coding-agent");

      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      sendFromServer({
        type: "new_incident",
        incident_id: "incident-ws-test",
        task: "Test workdir",
        api_key: "sk-key",
      });

      // Wait for execution to complete
      await waitForMessage(
        (m) => m.type === "agent_completed" && m.incident_id === "incident-ws-test",
      );

      expect(createAgentSession).toHaveBeenCalledWith(
        expect.objectContaining({
          cwd: "/tmp/test-workspaces/incident-ws-test",
        }),
      );
    });

    it("should start the session without a subagent tool or excluded tools", async () => {
      const { createAgentSession } = await import("@earendil-works/pi-coding-agent");

      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      sendFromServer({
        type: "new_incident",
        incident_id: "incident-exclude-tools",
        task: "Test tool exclusion",
        api_key: "sk-key",
      });

      await waitForMessage(
        (m) => m.type === "agent_completed" && m.incident_id === "incident-exclude-tools",
      );

      const opts = (createAgentSession as any).mock.calls.at(-1)[0];
      expect(opts.excludeTools).toBeUndefined();
      const names = opts.customTools.map((t: any) => t.name);
      expect(names).toContain("gateway_call");
      expect(names).not.toContain("subagent");
    });

    it("should echo run_id on agent_output and agent_completed frames", async () => {
      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      sendFromServer({
        type: "new_incident",
        incident_id: "incident-runid",
        task: "Test run_id propagation",
        api_key: "sk-test-key",
        model: "o4-mini",
        run_id: "run-aaaa-bbbb",
      });

      const completedMsg = await waitForMessage(
        (m) => m.type === "agent_completed" && m.incident_id === "incident-runid",
      );
      expect(completedMsg).toBeDefined();
      expect(completedMsg!.run_id).toBe("run-aaaa-bbbb");

      // Output frames must also carry the same run_id so the API can drop
      // late frames from a superseded run.
      const outputMsgs = allServerMessages.filter(
        (m) => m.type === "agent_output" && m.incident_id === "incident-runid",
      );
      expect(outputMsgs.length).toBeGreaterThanOrEqual(1);
      for (const m of outputMsgs) {
        expect(m.run_id).toBe("run-aaaa-bbbb");
      }
    });

    it("should pass run_id to the runner on new_incident and continue_incident", async () => {
      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      const runner = (orchestrator as any).runner;
      const executeSpy = vi.spyOn(runner, "execute");
      const resumeSpy = vi.spyOn(runner, "resume");

      sendFromServer({
        type: "new_incident",
        incident_id: "incident-runid-pass",
        task: "t",
        api_key: "sk-key",
        run_id: "run-exec-1",
      });
      await waitForMessage((m) => m.type === "agent_completed" && m.incident_id === "incident-runid-pass");
      expect((executeSpy.mock.calls.at(-1)?.[0] as any).runId).toBe("run-exec-1");

      sendFromServer({
        type: "continue_incident",
        incident_id: "incident-runid-pass",
        session_id: "s",
        message: "more",
        api_key: "sk-key",
        run_id: "run-resume-2",
      });
      await waitForMessage(
        (m) => m.type === "agent_completed" && m.incident_id === "incident-runid-pass" && m.run_id === "run-resume-2",
      );
      expect((resumeSpy.mock.calls.at(-1)?.[0] as any).runId).toBe("run-resume-2");
    });

    it("should leave runId unset when the frame has no run_id", async () => {
      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      const runner = (orchestrator as any).runner;
      const executeSpy = vi.spyOn(runner, "execute");

      sendFromServer({
        type: "new_incident",
        incident_id: "incident-runid-none",
        task: "t",
        api_key: "sk-key",
      });
      await waitForMessage((m) => m.type === "agent_completed" && m.incident_id === "incident-runid-none");
      expect((executeSpy.mock.calls.at(-1)?.[0] as any).runId).toBeUndefined();
    });

    it("should echo run_id on agent_error when LLM settings are missing", async () => {
      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      sendFromServer({
        type: "new_incident",
        incident_id: "incident-runid-err",
        task: "Trigger missing-key path",
        run_id: "run-zzz",
        // no api_key → orchestrator emits an immediate agent_error
      });

      const errorMsg = await waitForMessage(
        (m) => m.type === "agent_error" && m.incident_id === "incident-runid-err",
      );
      expect(errorMsg).toBeDefined();
      expect(errorMsg!.run_id).toBe("run-zzz");
      expect(errorMsg!.error).toContain("Missing LLM settings");
    });

    it("should abort the in-flight session before starting a new run with the same incident_id", async () => {
      // Make the first run hang so the second arrives while it is still active.
      let resolveFirst: (() => void) | undefined;
      mockSession.prompt.mockImplementationOnce(
        () =>
          new Promise<void>((resolve) => {
            resolveFirst = resolve;
          }),
      );

      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      sendFromServer({
        type: "new_incident",
        incident_id: "incident-supersede",
        task: "first run",
        api_key: "sk-test-key",
        model: "o4-mini",
        run_id: "run-1",
      });

      // Wait until the first run has registered an active session.
      const runner = orchestrator.getRunner();
      const start = Date.now();
      while (!runner.hasActiveSession("incident-supersede") && Date.now() - start < 2000) {
        await sleep(20);
      }
      expect(runner.hasActiveSession("incident-supersede")).toBe(true);

      const firstAbort = mockSession.abort;

      sendFromServer({
        type: "new_incident",
        incident_id: "incident-supersede",
        task: "second run",
        api_key: "sk-test-key",
        model: "o4-mini",
        run_id: "run-2",
      });

      // The orchestrator must abort the in-flight session before allowing the
      // replacement to run; otherwise two concurrent sessions share the
      // activeSessions slot and the first one's finally clobbers the second.
      const abortStart = Date.now();
      while (firstAbort.mock.calls.length === 0 && Date.now() - abortStart < 2000) {
        await sleep(20);
      }
      expect(firstAbort).toHaveBeenCalled();

      // Unblock the first run so cleanup completes before the test ends.
      resolveFirst?.();
    });

    it("should not bootstrap a second launch while the first launch is still bootstrapping", async () => {
      // Reproduces the bootstrap-window race: a second new_incident arriving
      // during the first launch's createAgentSession() must NOT start its
      // own bootstrap in parallel — both runs would share the same workDir
      // and tool-call traffic. The launch chain queues the second behind the
      // first's "registered" signal so abortInFlightSession can target the
      // first run's session instead of seeing an empty activeSessions.
      const piMono = await import("@earendil-works/pi-coding-agent");
      const createAgentSessionMock = piMono.createAgentSession as ReturnType<
        typeof vi.fn
      >;
      createAgentSessionMock.mockClear();

      const sessionA = createMockSession();
      const sessionB = createMockSession();

      // Hold A's prompt so the run doesn't finish naturally before B arrives.
      sessionA.prompt.mockImplementationOnce(() => new Promise<void>(() => {}));

      // Hold A's createAgentSession in-flight so B arrives during A's
      // bootstrap window (after abortInFlightSession but before
      // activeSessions.set).
      let releaseA: (() => void) | undefined;
      let aBootstrapEntered = false;
      createAgentSessionMock.mockImplementationOnce(async () => {
        aBootstrapEntered = true;
        await new Promise<void>((r) => {
          releaseA = r;
        });
        return { session: sessionA };
      });
      createAgentSessionMock.mockImplementationOnce(async () => ({
        session: sessionB,
      }));

      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      sendFromServer({
        type: "new_incident",
        incident_id: "incident-bootstrap-race",
        task: "first",
        api_key: "sk-test-key",
        model: "o4-mini",
        run_id: "run-1",
      });

      // Wait until A's bootstrap is in-flight (createAgentSession called and
      // awaiting our release signal).
      const enterStart = Date.now();
      while (!aBootstrapEntered && Date.now() - enterStart < 2000) {
        await sleep(20);
      }
      expect(aBootstrapEntered).toBe(true);

      // Send B while A is still bootstrapping. Without the launch chain B
      // would race past abortInFlightSession (which sees no active session)
      // and start its own bootstrap immediately.
      sendFromServer({
        type: "new_incident",
        incident_id: "incident-bootstrap-race",
        task: "second",
        api_key: "sk-test-key",
        model: "o4-mini",
        run_id: "run-2",
      });

      // Give B's wrapper microtasks a chance to run. createAgentSession must
      // still have been called only once — B is queued behind A's
      // registration.
      await sleep(200);
      expect(createAgentSessionMock).toHaveBeenCalledTimes(1);
      expect(sessionA.abort).not.toHaveBeenCalled();

      // Release A's bootstrap. A registers, B's chain wait unblocks,
      // abortInFlightSession aborts A, then B bootstraps its own session.
      releaseA?.();

      const startBootstrap = Date.now();
      while (
        createAgentSessionMock.mock.calls.length < 2 &&
        Date.now() - startBootstrap < 2000
      ) {
        await sleep(20);
      }
      expect(createAgentSessionMock).toHaveBeenCalledTimes(2);
      expect(sessionA.abort).toHaveBeenCalled();
    });

    it("should pass skillsOverride when enabled_skills is provided", async () => {
      const { DefaultResourceLoader } = await import("@earendil-works/pi-coding-agent");

      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      sendFromServer({
        type: "new_incident",
        incident_id: "incident-skills-filter",
        task: "Test skill filtering",
        api_key: "sk-key",
        enabled_skills: ["linux-agent", "zabbix-analyst"],
      });

      await waitForMessage(
        (m) => m.type === "agent_completed" && m.incident_id === "incident-skills-filter",
      );

      // Verify DefaultResourceLoader was called with a skillsOverride function
      const constructorCall = (DefaultResourceLoader as any).mock.calls.at(-1)[0];
      expect(constructorCall.skillsOverride).toBeTypeOf("function");

      // Verify the filter function works correctly
      const mockSkills = [
        { name: "linux-agent" },
        { name: "disabled-skill" },
        { name: "zabbix-analyst" },
      ];
      const result = constructorCall.skillsOverride({
        skills: mockSkills,
        diagnostics: [],
      });
      expect(result.skills.map((s: any) => s.name)).toEqual(["linux-agent", "zabbix-analyst"]);
    });

    it("should not set skillsOverride when enabled_skills is absent", async () => {
      const { DefaultResourceLoader } = await import("@earendil-works/pi-coding-agent");

      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      sendFromServer({
        type: "new_incident",
        incident_id: "incident-no-skills-filter",
        task: "Test no skill filtering",
        api_key: "sk-key",
        // No enabled_skills
      });

      await waitForMessage(
        (m) => m.type === "agent_completed" && m.incident_id === "incident-no-skills-filter",
      );

      const constructorCall = (DefaultResourceLoader as any).mock.calls.at(-1)[0];
      expect(constructorCall.skillsOverride).toBeUndefined();
    });
  });

  // -----------------------------------------------------------------------
  // Message routing: continue_incident
  // -----------------------------------------------------------------------

  describe("continue_incident routing", () => {
    it("should resume agent session on continue_incident", async () => {
      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      sendFromServer({
        type: "continue_incident",
        incident_id: "incident-010",
        session_id: "existing-session-id",
        message: "What about memory usage?",
        api_key: "sk-test-key",
        model: "o4-mini",
      });

      const completedMsg = await waitForMessage(
        (m) => m.type === "agent_completed" && m.incident_id === "incident-010",
      );
      expect(completedMsg).toBeDefined();
      expect(completedMsg!.incident_id).toBe("incident-010");

      // The mock session.prompt should have been called with the follow-up message
      expect(mockSession.prompt).toHaveBeenCalledWith("What about memory usage?");
    });

    it("should reject continue_incident with invalid incident_id", async () => {
      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      sendFromServer({
        type: "continue_incident",
        incident_id: "../../secret",
        session_id: "existing-session-id",
        message: "Follow up",
        api_key: "sk-test-key",
        model: "gpt-4o",
      });

      await sleep(200);
      expect(logs.some((l) => l.includes("invalid incident_id"))).toBe(true);
      expect(mockSession.prompt).not.toHaveBeenCalled();
    });

    it("should send error when continue_incident has no API key", async () => {
      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      sendFromServer({
        type: "continue_incident",
        incident_id: "incident-011",
        message: "Follow up",
        // No api_key
      });

      const errorMsg = await waitForMessage(
        (m) => m.type === "agent_error" && m.incident_id === "incident-011",
      );
      expect(errorMsg).toBeDefined();
      expect(errorMsg!.error).toContain("Missing LLM settings");
    });
  });

  // -----------------------------------------------------------------------
  // Message routing: cancel_incident
  // -----------------------------------------------------------------------

  describe("cancel_incident routing", () => {
    it("should cancel active runner and send error notification", async () => {
      // Make prompt long-running
      mockSession.prompt.mockImplementation(async () => {
        await sleep(5000);
      });

      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      // Start an incident
      sendFromServer({
        type: "new_incident",
        incident_id: "incident-020",
        task: "Long running task",
        api_key: "sk-test-key",
      });

      // Give it a moment to start
      await sleep(200);

      // Now cancel it
      sendFromServer({
        type: "cancel_incident",
        incident_id: "incident-020",
      });

      // Should get at least one cancellation error
      const errorMsg = await waitForMessage(
        (m) => m.type === "agent_error" && m.incident_id === "incident-020" && !!m.error?.includes("cancelled"),
      );
      expect(errorMsg).toBeDefined();
    });

    it("should ignore cancel for missing incident_id", async () => {
      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      sendFromServer({
        type: "cancel_incident",
        // No incident_id
      });

      await sleep(200);
      expect(logs.some((l) => l.includes("missing incident_id"))).toBe(true);
    });
  });

  // -----------------------------------------------------------------------
  // Message routing: proxy_config_update
  // -----------------------------------------------------------------------

  describe("proxy_config_update routing", () => {
    it("should cache proxy config", async () => {
      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      const proxyConfig: ProxyConfig = {
        url: "http://proxy:8080",
        no_proxy: "localhost",
        llm_enabled: true,
        slack_enabled: false,
        zabbix_enabled: false,
        victoria_metrics_enabled: false,
      };

      sendFromServer({
        type: "proxy_config_update",
        proxy_config: proxyConfig,
      });

      await sleep(200);
      expect(logs.some((l) => l.includes("Proxy configuration updated"))).toBe(true);
    });

    it("should use cached proxy config for new incidents when not provided in message", async () => {
      const { createAgentSession } = await import("@earendil-works/pi-coding-agent");

      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      // Set proxy config
      const proxyConfig: ProxyConfig = {
        url: "http://proxy:9090",
        no_proxy: "internal",
        llm_enabled: true,
        slack_enabled: false,
        zabbix_enabled: false,
        victoria_metrics_enabled: false,
      };

      sendFromServer({
        type: "proxy_config_update",
        proxy_config: proxyConfig,
      });

      await sleep(100);

      // Send incident without proxy_config - should use cached
      sendFromServer({
        type: "new_incident",
        incident_id: "incident-proxy-test",
        task: "Test proxy",
        api_key: "sk-key",
      });

      await waitForMessage(
        (m) => m.type === "agent_completed" && m.incident_id === "incident-proxy-test",
      );

      expect(createAgentSession).toHaveBeenCalled();
    });
  });

  // -----------------------------------------------------------------------
  // Message routing: unknown message type
  // -----------------------------------------------------------------------

  describe("unknown message type", () => {
    it("should log unknown message types", async () => {
      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      sendFromServer({
        type: "some_unknown_type" as any,
        incident_id: "test",
      });

      await sleep(200);
      expect(logs.some((l) => l.includes("Unknown message type: some_unknown_type"))).toBe(true);
    });
  });

  // -----------------------------------------------------------------------
  // Error propagation
  // -----------------------------------------------------------------------

  describe("error propagation", () => {
    it("should send error when runner throws", async () => {
      const { createAgentSession } = await import("@earendil-works/pi-coding-agent");
      (createAgentSession as any).mockRejectedValueOnce(new Error("Auth failed"));

      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      sendFromServer({
        type: "new_incident",
        incident_id: "incident-err-001",
        task: "Should fail",
        api_key: "sk-bad-key",
      });

      const errorMsg = await waitForMessage(
        (m) => m.type === "agent_error" && m.incident_id === "incident-err-001",
      );
      expect(errorMsg).toBeDefined();
      expect(errorMsg!.error).toContain("Auth failed");
    });

    it("should send error when runner result contains error", async () => {
      // Make the mock session throw
      mockSession.prompt.mockImplementationOnce(async () => {
        throw new Error("Model not found");
      });

      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      sendFromServer({
        type: "new_incident",
        incident_id: "incident-err-002",
        task: "Should error in result",
        api_key: "sk-key",
      });

      const errorMsg = await waitForMessage(
        (m) => m.type === "agent_error" && m.incident_id === "incident-err-002",
      );
      expect(errorMsg).toBeDefined();
      expect(errorMsg!.incident_id).toBe("incident-err-002");
    });
  });

  // -----------------------------------------------------------------------
  // LLM settings extraction
  // -----------------------------------------------------------------------

  describe("LLM settings extraction", () => {
    it("ignores subagent model fields an older API may still send", async () => {
      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      const runner = (orchestrator as any).runner;
      const executeSpy = vi.spyOn(runner, "execute");

      sendFromServer({
        type: "new_incident",
        incident_id: "incident-legacy-fields",
        task: "Test legacy frame",
        api_key: "sk-key",
        provider: "anthropic",
        model: "claude-sonnet-5",
        subagent_model: "claude-haiku-4-5",
        subagent_thinking_level: "low",
      });
      await waitForMessage((m) => m.type === "agent_completed" && m.incident_id === "incident-legacy-fields");
      const params = executeSpy.mock.calls.at(-1)?.[0] as any;
      expect(params.llmSettings).not.toHaveProperty("subagent_model");
      expect(params.llmSettings).not.toHaveProperty("subagent_thinking_level");
      expect(params.llmSettings.model).toBe("claude-sonnet-5");
    });

    it("should map thinking_level to thinking_level", async () => {
      const { createAgentSession } = await import("@earendil-works/pi-coding-agent");

      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      sendFromServer({
        type: "new_incident",
        incident_id: "incident-settings-001",
        task: "Test settings",
        api_key: "sk-key",
        model: "gpt-4o",
        thinking_level: "high",
      });

      await waitForMessage(
        (m) => m.type === "agent_completed" && m.incident_id === "incident-settings-001",
      );

      expect(createAgentSession).toHaveBeenCalledWith(
        expect.objectContaining({ thinkingLevel: "high" }),
      );
    });

    it("should default model to gpt-5.5 when not specified", async () => {
      const { createAgentSession } = await import("@earendil-works/pi-coding-agent");
      const { getBuiltinModel } = await import("@earendil-works/pi-ai/providers/all");

      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      sendFromServer({
        type: "new_incident",
        incident_id: "incident-settings-002",
        task: "Test default model",
        api_key: "sk-key",
        // No model specified
      });

      await waitForMessage(
        (m) => m.type === "agent_completed" && m.incident_id === "incident-settings-002",
      );

      // getBuiltinModel should have been called with "gpt-5.5" (matches database default)
      expect(getBuiltinModel).toHaveBeenCalledWith("openai", "gpt-5.5");
    });
  });

  // -----------------------------------------------------------------------
  // Message routing: oneshot_llm_request
  // -----------------------------------------------------------------------

  describe("oneshot_llm_request routing", () => {
    it("routes a oneshot_llm_request to a oneshot_llm_response with matching request_id", async () => {
      completeMock.mockResolvedValueOnce(makeAssistantText("hello world"));

      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      sendFromServer({
        type: "oneshot_llm_request",
        request_id: "req-abc",
        api_key: "sk-key",
        model: "o4-mini",
        provider: "openai",
        thinking_level: "medium",
        system: "be concise",
        user: "summarize",
        max_tokens: 64,
        temperature: 0.2,
      });

      const resp = await waitForMessage(
        (m) => m.type === "oneshot_llm_response" && m.request_id === "req-abc",
      );
      expect(resp).toBeDefined();
      expect(resp!.summary).toBe("hello world");
      expect(resp!.error).toBeUndefined();

      const responses = allServerMessages.filter(
        (m) => m.type === "oneshot_llm_response" && m.request_id === "req-abc",
      );
      expect(responses).toHaveLength(1);
      expect(completeMock).toHaveBeenCalledTimes(1);
      const opts = completeMock.mock.calls[0][2];
      expect(opts.maxTokens).toBe(64);
      expect(opts.temperature).toBe(0.2);
      expect(opts.apiKey).toBe("sk-key");
    });

    it("forwards top_p/top_k through the payload hook and leaves it off when unset", async () => {
      completeMock.mockResolvedValueOnce(makeAssistantText("tuned"));

      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      sendFromServer({
        type: "oneshot_llm_request",
        request_id: "req-sampling",
        api_key: "sk-key",
        model: "o4-mini",
        provider: "openai",
        user: "summarize",
        temperature: 0.2,
        top_p: 0.9,
        top_k: 40,
      });

      await waitForMessage(
        (m) => m.type === "oneshot_llm_response" && m.request_id === "req-sampling",
      );

      // top_p has no StreamOptions equivalent, so it can only arrive via onPayload.
      const opts = completeMock.mock.calls[0][2];
      expect(typeof opts.onPayload).toBe("function");
      const patched = opts.onPayload({ model: "o4-mini" }, { api: "openai-responses", provider: "openai" });
      expect(patched).toMatchObject({ top_p: 0.9 });

      // Nothing configured => no hook at all, so requests stay byte-identical
      // to the pre-feature behaviour.
      completeMock.mockResolvedValueOnce(makeAssistantText("plain"));
      sendFromServer({
        type: "oneshot_llm_request",
        request_id: "req-plain",
        api_key: "sk-key",
        model: "o4-mini",
        provider: "openai",
        user: "summarize",
        temperature: 0.2,
      });
      await waitForMessage(
        (m) => m.type === "oneshot_llm_response" && m.request_id === "req-plain",
      );
      expect(completeMock.mock.calls[1][2].onPayload).toBeUndefined();
    });

    it("sends an error response when LLM settings are missing", async () => {
      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      sendFromServer({
        type: "oneshot_llm_request",
        request_id: "req-no-key",
        user: "summarize",
        // no api_key
      });

      const resp = await waitForMessage(
        (m) => m.type === "oneshot_llm_response" && m.request_id === "req-no-key",
      );
      expect(resp).toBeDefined();
      expect(resp!.error).toContain("Missing LLM settings");
    });

    it("sends an error response when user prompt is missing", async () => {
      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      sendFromServer({
        type: "oneshot_llm_request",
        request_id: "req-no-user",
        api_key: "sk-key",
        // no user
      });

      const resp = await waitForMessage(
        (m) => m.type === "oneshot_llm_response" && m.request_id === "req-no-user",
      );
      expect(resp).toBeDefined();
      expect(resp!.error).toContain("Missing user prompt");
    });

    it("propagates pi-ai errors as the error field on the response", async () => {
      completeMock.mockRejectedValueOnce(new Error("provider blew up"));

      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      sendFromServer({
        type: "oneshot_llm_request",
        request_id: "req-fail",
        api_key: "sk-key",
        user: "summarize",
      });

      const resp = await waitForMessage(
        (m) => m.type === "oneshot_llm_response" && m.request_id === "req-fail",
      );
      expect(resp).toBeDefined();
      expect(resp!.error).toContain("provider blew up");
    });

    it("ignores oneshot_llm_request when request_id is missing", async () => {
      await orchestrator.start();
      await waitForMessage((m) => m.type === "status");

      sendFromServer({
        type: "oneshot_llm_request",
        api_key: "sk-key",
        user: "summarize",
        // no request_id
      });

      await sleep(200);
      expect(logs.some((l) => l.includes("missing request_id"))).toBe(true);
      expect(
        allServerMessages.some((m) => m.type === "oneshot_llm_response"),
      ).toBe(false);
    });
  });

  // -----------------------------------------------------------------------
  // Graceful shutdown
  // -----------------------------------------------------------------------

  describe("graceful shutdown", () => {
    it("should handle stop called multiple times gracefully", async () => {
      await orchestrator.start();
      await orchestrator.stop();
      // Second stop should not throw
      await orchestrator.stop();
      expect(orchestrator.isStopped()).toBe(true);
    });
  });
});

// ---------------------------------------------------------------------------
// Helper
// ---------------------------------------------------------------------------

function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms));
}
