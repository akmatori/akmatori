/**
 * Follows the gateway calls of one execute_script script, so that a call
 * without `await` does not vanish: its result, or its error, would be lost and
 * the model would see, for example, `{}`, `[object Promise]` or `(no output)`.
 */

/** The message of anything that a script can throw, also `undefined`. */
export function errorText(err: unknown): string {
  try {
    return String((err as Error | undefined)?.message ?? err);
  } catch {
    return "unknown error";
  }
}

interface Call {
  fn: string;
  /** Something waits for the call: await, return, .then, Promise.all, ... */
  waitedFor: boolean;
  /** Set when the call has failed. */
  error?: string;
}

/** What the model must read about the calls of a script that has ended. */
export interface ScriptCallReport {
  /** The script ends with this error: nothing waited for a call. */
  error?: string;
  /** One line after the output or the error: calls were still running, but not forgotten. */
  note?: string;
}

export class ScriptCalls {
  /** Calls that are running or have failed. */
  private readonly calls = new Set<Call>();
  private ended = false;

  /** Run one call of the script function `fn`. */
  start<T>(fn: string, work: () => Promise<T>): Promise<T> {
    // After the end nobody reads the result, and a rejection would have no
    // handler, so a promise that is still open when the script ends stays open.
    if (this.ended) return new Promise<T>(() => {});
    const call: Call = { fn, waitedFor: false };
    this.calls.add(call);
    const promise = new Promise<T>((resolve, reject) => {
      work().then(
        (value) => {
          this.calls.delete(call);
          if (!this.ended) resolve(value);
        },
        (err) => {
          call.error = errorText(err);
          if (!this.ended) reject(err);
        },
      );
    });
    promise.catch(() => {});
    // await, return, Promise.all, Promise.race, .catch and .finally in the
    // script all read this property: its vm context has its own Promise class.
    const then = promise.then.bind(promise);
    promise.then = ((...handlers: [any?, any?]) => {
      call.waitedFor = true;
      return then(...handlers);
    }) as typeof promise.then;
    return promise;
  }

  /**
   * Call this when the script has returned or thrown. `stop` ends the requests
   * that are still running.
   */
  async finish(stop: () => void): Promise<ScriptCallReport> {
    const running = [...this.calls].filter((call) => call.error === undefined);
    const failures = [...this.calls].filter((call) => call.error !== undefined);
    this.end();
    // At once: after the wait below, a request could already be on its way.
    stop();
    // Let an `await` that the script has just reached register itself.
    await new Promise<void>((resolve) => process.nextTick(resolve));

    const lost = running.filter((call) => !call.waitedFor);
    const failed = failures.find((call) => !call.waitedFor);
    const waitedFor = running.length - lost.length;
    const note = waitedFor > 0
      ? `Still running: ${waitedFor} call(s) had not finished when the script ended. The requests were stopped, ` +
        "and each may or may not have reached the gateway. To get a result, await the call before the script ends."
      : undefined;

    if (lost.length > 0) {
      const names = [...new Set(lost.map((call) => call.fn))].join(", ");
      const lines = [
        `Missing await: the script ended without waiting for ${lost.length} call(s) that were still running (${names}), ` +
          "so the results are lost. Put await before the call, for example: " +
          'const result = await gateway_call("ssh.execute_command", { command: "uptime" }, "prod-ssh"). ' +
          "For several calls use await Promise.all([...]). " +
          "The requests were stopped, and each may or may not have reached the gateway: " +
          "if a call changes something, check the current state before you repeat it.",
      ];
      if (failed) lines.push(`Another call without await failed: ${failed.error}`);
      return { error: lines.join("\n"), note };
    }
    return { error: failed && `Script execution error: ${failed.error}`, note };
  }

  /** The script has ended: its open promises stay open from now on. */
  end(): void {
    this.ended = true;
  }
}
