import { describe, it, expect } from "vitest";
import { createSecretMaskExtension, maskMessage } from "../src/secret-mask-extension.js";

type Handler = (event: any) => any;

function register(): Record<string, Handler> {
  const handlers: Record<string, Handler> = {};
  createSecretMaskExtension()({ on: (name: string, handler: Handler) => (handlers[name] = handler) } as never);
  return handlers;
}

const toolCall = () => ({
  role: "assistant",
  content: [
    { type: "thinking", thinking: "password=hunter2", thinkingSignature: "sig" },
    { type: "toolCall", id: "1", name: "bash", arguments: { command: "redis-cli -a hunter2 ping" } },
  ],
});

describe("secret mask extension", () => {
  it("masks the arguments of earlier tool calls in a request, not in the session", () => {
    const messages = [{ role: "user", content: "hello" }, toolCall()];
    const result = register().context({ messages });
    expect(result.messages[1].content[1].arguments.command).toMatch(/^redis-cli -a \[MASKED:password#[0-9a-f]{6}\] ping$/);
    expect(messages[1]).toEqual(toolCall());
    expect(result.messages[0]).toBe(messages[0]);
  });

  it("leaves thinking alone: the provider has signed it", () => {
    expect((maskMessage(toolCall()).content[0] as { thinking: string }).thinking).toBe("password=hunter2");
  });

  it("changes nothing without a secret", () => {
    expect(register().context({ messages: [{ role: "user", content: [{ type: "text", text: "df -h" }] }] })).toBeUndefined();
    expect(register().before_agent_start({ systemPrompt: "Be brief." })).toBeUndefined();
  });

  it("masks the system prompt", () => {
    expect(register().before_agent_start({ systemPrompt: "password: hunter2" }).systemPrompt).not.toContain("hunter2");
  });

  it("masks the messages that compaction sends", () => {
    const preparation = { messagesToSummarize: [toolCall()], turnPrefixMessages: [{ role: "user", content: "password=hunter2" }] };
    register().session_before_compact({ preparation });
    const [call] = preparation.messagesToSummarize;
    expect(JSON.stringify(call.content[1])).not.toContain("hunter2");
    expect(JSON.stringify(preparation.turnPrefixMessages)).not.toContain("hunter2");
  });
});
