/**
 * pi extension that masks known secret formats in everything a session sends
 * to the LLM and that is not a new tool result (tool-output-limit.ts does
 * those): the system prompt, messages, and the arguments of earlier tool calls,
 * which every request repeats. The tools themselves run with the original
 * arguments.
 */

import type { ExtensionFactory } from "@earendil-works/pi-coding-agent";
import { maskText, maskValue } from "./secret-mask.js";

/** What the model must know about the marks. Appended to the system prompt. */
export const MASK_NOTE = `

# Masked secrets

Many secrets in tool results and other texts are replaced by a mark such as [MASKED:password#1f3a9c]. The code after # is made from the masked text: equal codes almost always mean equal values, different codes usually mean different values. Use that as a hint, for example when an application and its database seem to hold different passwords. If other characters are attached to a mark, as in [MASKED:password#1f3a9c]&x7, it may stand for only a part of the value: do not compare its code. Never use a mark as a value in a command.`;

interface MessageLike {
  role: string;
  content?: unknown;
}

/** Masks one message; returns the same object when nothing was masked. */
export function maskMessage<T extends MessageLike>(message: T): T {
  const { content } = message;
  if (typeof content === "string") {
    const text = maskText(content);
    return text === content ? message : { ...message, content: text };
  }
  if (!Array.isArray(content)) return message;
  const masked = content.map((part: { type?: string; text?: unknown; arguments?: unknown }) => {
    if (part?.type === "text" && typeof part.text === "string") {
      const text = maskText(part.text);
      return text === part.text ? part : { ...part, text };
    }
    if (part?.type === "toolCall") {
      const args = maskValue(part.arguments);
      return args === part.arguments ? part : { ...part, arguments: args };
    }
    return part; // images, and thinking, which providers sign
  });
  return masked.some((part, i) => part !== content[i]) ? { ...message, content: masked } : message;
}

/** Masks the messages in place. Returns true when one changed. */
function maskAll(messages: MessageLike[] | undefined): boolean {
  let changed = false;
  messages?.forEach((message, i) => {
    const masked = maskMessage(message);
    if (masked !== message) {
      messages[i] = masked;
      changed = true;
    }
  });
  return changed;
}

export function createSecretMaskExtension(): ExtensionFactory {
  return (pi) => {
    pi.on("before_agent_start", (event) => {
      const systemPrompt = maskText(event.systemPrompt);
      return systemPrompt === event.systemPrompt ? undefined : { systemPrompt };
    });
    // Before each request. `messages` is a copy: the session keeps the original.
    pi.on("context", (event) => {
      const messages = [...event.messages];
      return maskAll(messages) ? { messages } : undefined;
    });
    // Compaction sends the old messages to the LLM without a "context" event.
    pi.on("session_before_compact", (event) => {
      const { messagesToSummarize, turnPrefixMessages } = event.preparation;
      maskAll(messagesToSummarize as MessageLike[]);
      maskAll(turnPrefixMessages as MessageLike[]);
      return undefined;
    });
  };
}
