/**
 * Models sometimes call a gateway tool by its own name, for example
 * `runbooks.search`. pi then answers "Tool runbooks.search not found", which
 * does not say what to do instead.
 */

import type { ExtensionFactory } from "@earendil-works/pi-coding-agent";

/** What the model reads after pi's error. */
export function notFoundHint(toolName: string): string {
  const name = JSON.stringify(toolName);
  return (
    `Use gateway_call: if ${name} is a gateway tool, call it through gateway_call with this name as tool_name: ` +
    `gateway_call({ tool_name: ${name}, args: { ... } })`
  );
}

/**
 * pi extension that adds the hint for names with a dot. The tool never runs,
 * so there is no `tool_result` event; the message itself is replaced, before
 * pi stores it and sends it to the model.
 */
export function createToolNotFoundHintExtension(): ExtensionFactory {
  return (pi) => {
    pi.on("message_end", ({ message }) => {
      if (message.role !== "toolResult" || !message.isError || !message.toolName.includes(".")) return undefined;
      const [part] = message.content;
      if (part?.type !== "text" || part.text !== `Tool ${message.toolName} not found`) return undefined;
      const text = `${part.text}\n\n${notFoundHint(message.toolName)}`;
      return { message: { ...message, content: [{ type: "text" as const, text }] } };
    });
  };
}
