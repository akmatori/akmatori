/**
 * The forms in which a model may write a gateway_call, and the errors that
 * show the right form.
 */

type Fields = Record<string, unknown>;

function isObject(value: unknown): value is Fields {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function invalidCall(reason: string): Error {
  return new Error(
    `Invalid gateway_call: ${reason}. This call was not sent. Write ` +
      `await gateway_call("ssh.execute_command", { command: "uptime" }, "prod-ssh") or ` +
      `await gateway_call({ tool_name: "ssh.execute_command", args: { command: "uptime" }, instance: "prod-ssh" })`,
  );
}

/**
 * Read the arguments of a gateway_call in a script. Both forms are valid:
 * `(tool_name, args, instance)` and `({ tool_name, args, instance })`.
 */
export function parseScriptCall(params: unknown[]): { toolName: string; args: Fields; instance?: string } {
  const [first, ...rest] = params;
  const objectForm = isObject(first);
  const { tool_name: toolName, args, instance } = objectForm
    ? first
    : { tool_name: first, args: rest[0], instance: rest[1] };
  if (typeof toolName !== "string") {
    throw invalidCall("the first argument must be the tool name or an object with tool_name");
  }
  if (rest.slice(objectForm ? 0 : 2).some((value) => value !== undefined)) {
    throw invalidCall(objectForm ? "the object must be the only argument" : "there are more than three arguments");
  }
  if (args !== undefined && args !== null && !isObject(args)) {
    throw invalidCall("args must be an object");
  }
  if (instance !== undefined && instance !== null && typeof instance !== "string") {
    throw invalidCall("instance must be a string");
  }
  return { toolName, args: args ?? {}, instance: instance ?? undefined };
}
