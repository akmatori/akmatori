/**
 * Gateway tool definitions for the pi-mono coding agent.
 *
 * Registers `gateway_call` and supporting tools as custom tools for the
 * pi-mono coding agent. The agent calls tools on the MCP Gateway directly
 * via the TypeScript GatewayClient.
 */

import { toModelText, jsonTextToModelText } from "./model-text.js";
import { Type, type Static } from "typebox";
import { defineTool } from "@earendil-works/pi-coding-agent";
import type { GatewayClient, CallResult, ListToolsResult, ToolDetailResult } from "./gateway-client.js";
import { ScriptError, ScriptExecutor } from "./script-executor.js";
import { misplacedFieldError } from "./gateway-call-form.js";
import { limitToolOutput } from "./tool-output-limit.js";

// Re-export the ToolDefinition type from pi-coding-agent for convenience.
// We define our own compatible interface to avoid tight coupling with the
// extension system's full type surface (renderCall, renderResult, etc.).
// The `customTools` option on createAgentSession accepts this shape.

export interface GatewayToolContext {
  client: GatewayClient;
}

// ---------------------------------------------------------------------------
// gateway_call tool schema
// ---------------------------------------------------------------------------

export const GatewayCallParams = Type.Object({
  tool_name: Type.String({ description: "The MCP tool name to call (e.g. 'ssh.execute_command', 'zabbix.get_problems')" }),
  args: Type.Record(Type.String(), Type.Unknown(), { description: "Arguments to pass to the tool" }),
  instance: Type.Optional(Type.String({ description: "Logical name of the tool instance to use (optional, falls back to default)" })),
});

export type GatewayCallInput = Static<typeof GatewayCallParams>;

// ---------------------------------------------------------------------------
// list_tools_for_tool_type tool schema
// ---------------------------------------------------------------------------

export const ListToolsForToolTypeParams = Type.Object({
  tool_type: Type.String({ description: "Tool type to list (e.g. 'ssh', 'zabbix', 'victoria_metrics'). Use list_tool_types to see available types." }),
});

export type ListToolsForToolTypeInput = Static<typeof ListToolsForToolTypeParams>;

// ---------------------------------------------------------------------------
// get_tool_detail tool schema
// ---------------------------------------------------------------------------

export const GetToolDetailParams = Type.Object({
  tool_name: Type.String({ description: "The full tool name to get details for (e.g. 'ssh.execute_command')" }),
});

export type GetToolDetailInput = Static<typeof GetToolDetailParams>;

// ---------------------------------------------------------------------------
// execute_script tool schema
// ---------------------------------------------------------------------------

export const ExecuteScriptParams = Type.Object({
  code: Type.String({ description: "JavaScript code to execute in an isolated sandbox. Pre-injected globals: gateway_call(), list_tools_for_tool_type(), list_tool_types(), get_tool_detail(), console.log(), and fs (synchronous: readFileSync, writeFileSync, existsSync, readdirSync, mkdirSync). Top-level await works for gateway functions. Do NOT use require() or import()." }),
});

export type ExecuteScriptInput = Static<typeof ExecuteScriptParams>;

// ---------------------------------------------------------------------------
// Tool definition factory
// ---------------------------------------------------------------------------

/**
 * Create the `gateway_call` tool definition for registration with pi-mono.
 *
 * The returned object conforms to the `ToolDefinition` interface expected by
 * `createAgentSession({ customTools: [...] })`.
 */
/**
 * Codemode-only companion of `gateway_call`.
 *
 * pi's `codemode` tool runs model-written JavaScript in a QuickJS sandbox
 * with no file system, so a script cannot follow the "full output saved to
 * <file>" hint that `gateway_call` returns for results >= 32 KB. This tool has
 * `exposure: "codemode"`: it is never declared to the model directly, only
 * callable as `tools.gateway_fetch(...)` from a script, and it returns the
 * complete result inline (JSON text) so the script can filter it and return
 * a small summary. Same gateway, same incident allowlist, same routing.
 */
export function createGatewayFetchTool(ctx: GatewayToolContext) {
  return defineTool({
    name: "gateway_fetch",
    label: "Gateway Fetch (codemode)",
    description:
      "Call a tool on the MCP Gateway from a codemode script and receive the COMPLETE result as JSON text " +
      "(no 32 KB preview, no output file). Same tool names, args and instance names as gateway_call. " +
      "Reduce the data in the script and return only what the investigation needs.",
    parameters: GatewayCallParams,
    exposure: "codemode",
    namespace: {
      name: "akmatori",
      description: "Akmatori MCP Gateway tools (SSH, Zabbix, VictoriaMetrics, Grafana, ...)",
    },
    execute: async (
      _toolCallId: string,
      params: GatewayCallInput,
      signal: AbortSignal | undefined,
      _onUpdate: unknown,
    ) => {
      try {
        const misplaced = misplacedFieldError(params, "gateway_fetch");
        if (misplaced) throw new Error(misplaced);
        const result: CallResult = await ctx.client.call(
          params.tool_name,
          params.args as Record<string, unknown>,
          params.instance,
          signal,
          { inline: true },
        );
        const text = typeof result.data === "string" ? result.data : JSON.stringify(result.data);
        return {
          content: [{ type: "text" as const, text }],
          details: {},
        };
      } catch (err) {
        const message = err instanceof Error ? err.message : String(err);
        return {
          content: [{ type: "text" as const, text: `Error: ${message}` }],
          details: {},
        };
      }
    },
  });
}

export function createGatewayCallTool(ctx: GatewayToolContext) {
  return defineTool({
    name: "gateway_call",
    label: "Gateway Call",
    description:
      "Call a tool on the MCP Gateway. Use this to execute infrastructure tools " +
      "(SSH commands, Zabbix queries, VictoriaMetrics queries, etc.) by name. " +
      "connected-tools/SKILL.md lists every available tool and its logical instance names.",
    // promptSnippet is required since pi-mono 0.59.0 for the tool to appear
    // in the "Available tools" section of the system prompt.
    promptSnippet:
      "Call infrastructure tools (SSH, Zabbix, VictoriaMetrics, etc.) on the MCP Gateway by name",
    promptGuidelines: [
      "Use gateway_call to invoke infrastructure tools. Always include the args parameter as an object, even if empty: gateway_call({ tool_name: \"...\", args: {} })",
      "Every connected tool is available to every skill. connected-tools/SKILL.md lists them with logical names, parameters and examples. Read it before the first call; pass the logical name as instance when a tool type has several instances.",
      "Example: gateway_call({ tool_name: \"ssh.execute_command\", args: { command: \"uptime\", servers: [\"web-01\"] }, instance: \"prod-ssh\" })",
      "Example: gateway_call({ tool_name: \"zabbix.get_problems\", args: { severity_min: 3 }, instance: \"prod-zabbix\" })",
      "For large result sets, the output is automatically saved to a file and a preview is returned.",
    ],
    parameters: GatewayCallParams,
    execute: async (
      _toolCallId: string,
      params: GatewayCallInput,
      signal: AbortSignal | undefined,
      _onUpdate: unknown,
    ) => {
      try {
        // pi's validation lets unknown fields through.
        const misplaced = misplacedFieldError(params);
        if (misplaced) throw new Error(misplaced);
        const result: CallResult = await ctx.client.call(
          params.tool_name,
          params.args as Record<string, unknown>,
          params.instance,
          signal,
        );

        // Plain text, not JSON: multi-line stdout/logs stay readable.
        let text = toModelText(result.data);

        if (result.outputFile) {
          text += `\n\n[Full output saved to: ${result.outputFile}]`;
        }

        return {
          content: [{ type: "text" as const, text }],
          details: {},
        };
      } catch (err) {
        const message = err instanceof Error ? err.message : String(err);
        // Do not append the "use gateway_call" hint here — the agent is
        // already using gateway_call. The hint is only useful when the
        // pi-mono framework itself rejects a direct tool call attempt.
        return {
          content: [{ type: "text" as const, text: `Error: ${message}` }],
          details: {},
        };
      }
    },
  });
}

// ---------------------------------------------------------------------------
// list_tools_for_tool_type tool factory
// ---------------------------------------------------------------------------

/**
 * Create the `list_tools_for_tool_type` tool definition for registration with pi-mono.
 *
 * Allows the agent to discover available tools by listing all tools of a given type.
 */
export function createListToolsForToolTypeTool(ctx: GatewayToolContext) {
  return defineTool({
    name: "list_tools_for_tool_type",
    label: "List Tools For Tool Type",
    description:
      "List available infrastructure tools on the MCP Gateway filtered by tool type. " +
      "Returns all tools of the specified type with their descriptions and available instances. " +
      "Use this to discover what tools are available before calling them.",
    promptSnippet:
      "List available tools filtered by type (e.g. ssh, zabbix, victoria_metrics)",
    promptGuidelines: [
      "Call list_tool_types first to see available tool types. Then list tools by type: list_tools_for_tool_type({ tool_type: \"victoria_metrics\" }).",
      "Example: list_tools_for_tool_type({ tool_type: \"ssh\" }) — lists all SSH tools",
      "Example: list_tools_for_tool_type({ tool_type: \"victoria_metrics\" }) — lists VictoriaMetrics tools",
      "After finding a tool, use get_tool_detail to see its full parameter schema before calling it.",
    ],
    parameters: ListToolsForToolTypeParams,
    execute: async (
      _toolCallId: string,
      params: ListToolsForToolTypeInput,
      signal: AbortSignal | undefined,
      _onUpdate: unknown,
    ) => {
      try {
        const result: ListToolsResult = await ctx.client.listToolsByType(
          params.tool_type,
          signal,
        );

        const text = JSON.stringify(result, null, 2);
        return {
          content: [{ type: "text" as const, text }],
          details: {},
        };
      } catch (err) {
        const message = err instanceof Error ? err.message : String(err);
        return {
          content: [{ type: "text" as const, text: `Error: ${message}` }],
          details: {},
        };
      }
    },
  });
}

// ---------------------------------------------------------------------------
// get_tool_detail tool factory
// ---------------------------------------------------------------------------

/**
 * Create the `get_tool_detail` tool definition for registration with pi-mono.
 *
 * Returns the full JSON schema and available instances for a specific tool.
 */
export function createGetToolDetailTool(ctx: GatewayToolContext) {
  return defineTool({
    name: "get_tool_detail",
    label: "Get Tool Detail",
    description:
      "Get full details for a specific MCP Gateway tool, including its parameter schema " +
      "and available instances. Use this after list_tools_for_tool_type to understand how to call a tool.",
    promptSnippet:
      "Get full parameter schema and instances for a specific MCP Gateway tool",
    promptGuidelines: [
      "Use get_tool_detail to see the full parameter schema for a tool before calling it with gateway_call.",
      "Example: get_tool_detail({ tool_name: \"ssh.execute_command\" }) — shows parameters and instances",
    ],
    parameters: GetToolDetailParams,
    execute: async (
      _toolCallId: string,
      params: GetToolDetailInput,
      signal: AbortSignal | undefined,
      _onUpdate: unknown,
    ) => {
      try {
        const result: ToolDetailResult = await ctx.client.getToolDetail(
          params.tool_name,
          signal,
        );

        const text = JSON.stringify(result, null, 2);
        return {
          content: [{ type: "text" as const, text }],
          details: {},
        };
      } catch (err) {
        const message = err instanceof Error ? err.message : String(err);
        return {
          content: [{ type: "text" as const, text: `Error: ${message}` }],
          details: {},
        };
      }
    },
  });
}

// ---------------------------------------------------------------------------
// list_tool_types tool factory
// ---------------------------------------------------------------------------

/**
 * Create the `list_tool_types` tool definition for registration with pi-mono.
 *
 * Returns the list of available tool types for the current incident,
 * allowing the agent to see what's available before searching.
 */
export function createListToolTypesTool(ctx: GatewayToolContext) {
  return defineTool({
    name: "list_tool_types",
    label: "List Tool Types",
    description:
      "List all available tool types for this incident. Call this first to see what infrastructure " +
      "tools are available before using list_tools_for_tool_type.",
    promptSnippet:
      "List all available tool types for this incident (e.g. ssh, zabbix, victoria_metrics)",
    promptGuidelines: [
      "Call list_tool_types first to see what tool types are available (e.g. ssh, zabbix, victoria_metrics).",
      "Then use list_tools_for_tool_type with a specific type to find individual tools within that type.",
    ],
    parameters: Type.Object({}),
    execute: async (
      _toolCallId: string,
      _params: Record<string, never>,
      signal: AbortSignal | undefined,
      _onUpdate: unknown,
    ) => {
      try {
        const result = await ctx.client.listToolTypes(signal);
        const text = JSON.stringify(result, null, 2);
        return {
          content: [{ type: "text" as const, text }],
          details: {},
        };
      } catch (err) {
        const message = err instanceof Error ? err.message : String(err);
        return {
          content: [{ type: "text" as const, text: `Error: ${message}` }],
          details: {},
        };
      }
    },
  });
}

// ---------------------------------------------------------------------------
// execute_script tool factory
// ---------------------------------------------------------------------------

export interface ExecuteScriptToolContext {
  client: GatewayClient;
  workDir: string;
}

/**
 * Create the `execute_script` tool definition for registration with pi-mono.
 *
 * Runs agent-written JavaScript in an isolated vm context with built-in
 * gateway_call(), list_tools_for_tool_type(), and get_tool_detail() functions.
 */
export function createExecuteScriptTool(ctx: ExecuteScriptToolContext) {
  const executor = new ScriptExecutor({
    client: ctx.client,
    workDir: ctx.workDir,
  });

  return defineTool({
    name: "execute_script",
    label: "Execute Script",
    description:
      "Execute JavaScript code in an isolated sandbox with built-in gateway functions and synchronous file I/O. " +
      "Use this for batch operations, complex data processing, or orchestrating multiple tool calls. " +
      "IMPORTANT: require() and import() are NOT available. Use the pre-injected globals: gateway_call(), list_tools_for_tool_type(), get_tool_detail(), console.log(), and the synchronous fs object (readFileSync, writeFileSync, etc.).",
    promptSnippet:
      "Execute JavaScript in an isolated sandbox with gateway functions and file I/O for batch operations",
    promptGuidelines: [
      "Use execute_script for batch operations that require multiple gateway_call invocations or data processing.",
      "Top-level await is supported for gateway_call, list_tools_for_tool_type, and get_tool_detail only.",
      "IMPORTANT: Do NOT use require() or import() — they are not available. All globals (fs, gateway_call, etc.) are pre-injected.",
      "IMPORTANT: fs is synchronous only — use fs.readFileSync(path), NOT fs.readFile() or require('fs').",
      "Available fs methods: readFileSync(path), writeFileSync(path, data), existsSync(path), readdirSync(path), mkdirSync(path, {recursive: true})",
      "Example: const data = JSON.parse(fs.readFileSync('tool_outputs/result.json'));",
      "Example: const hosts = await gateway_call(\"zabbix.get_hosts\", {}); return hosts;",
      "Scripts time out after 5 minutes.",
      "Script output over 50 KB is cut to a preview; filter or summarize data inside the script instead of printing it raw.",
    ],
    parameters: ExecuteScriptParams,
    execute: async (
      _toolCallId: string,
      params: ExecuteScriptInput,
      signal: AbortSignal | undefined,
      _onUpdate: unknown,
    ) => {
      try {
        const result = await executor.execute(params.code, signal);

        // A returned object/array is shown as plain text (see model-text.ts).
        let text = jsonTextToModelText(result.output);
        if (result.logs.length > 0 && result.output !== result.logs.join("\n")) {
          text += `\n\n--- Console Output ---\n${result.logs.join("\n")}`;
        }

        // A script that prints a saved tool output re-inlines what gateway_call
        // kept out of the context (a 9.4 MB minified-JS grep match once broke
        // the next provider request), so cap it like gateway_call does.
        const limited = limitToolOutput(text, { name: "execute_script", workDir: ctx.workDir });
        // After the limit, so that it is not cut off.
        const note = result.note ? `\n\n${result.note}` : "";

        return {
          content: [{ type: "text" as const, text: limited.text + note }],
          details: {},
        };
      } catch (err) {
        const message = err instanceof Error ? err.message : String(err);
        // The error can carry the script's output, so it has the same limit.
        const limited = limitToolOutput(`Error: ${message}`, { name: "execute_script", workDir: ctx.workDir });
        const note = err instanceof ScriptError && err.note ? `\n\n${err.note}` : "";
        return {
          content: [{ type: "text" as const, text: limited.text + note }],
          details: {},
        };
      }
    },
  });
}
