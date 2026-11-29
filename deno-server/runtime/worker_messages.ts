// EXC-336: what a worker posts back, read once on the main thread for every
// worker of a function (a warm one, or one per request).
import type { InvokeResponse } from "./invoke_errors.ts";
import type { RefusalEntry } from "./refusals.ts";

// deno-lint-ignore no-explicit-any
type WorkerMessage = Record<string, any>;

/** A console line a worker posted, with defaults for anything malformed. */
export function logEntryFrom(msg: WorkerMessage, now: number): RefusalEntry {
  return {
    level: typeof msg.level === "string" ? msg.level : "log",
    msg: typeof msg.msg === "string" ? msg.msg : "",
    ts: typeof msg.ts === "number" ? msg.ts : now,
  };
}

/** The project part of a runtime id (`${projectId}__${fnId}`); "" for ids without one. */
export function projectIdOf(runtimeId: string): string {
  const sep = runtimeId.indexOf("__");
  return sep > 0 ? runtimeId.slice(0, sep) : "";
}

interface SettlablePending {
  timeout: number;
  worker: Worker;
  resolve: (response: InvokeResponse) => void;
  reject: (error: Error) => void;
}

/**
 * A worker answered a request: hand the reply to the request waiting for it by
 * id, and count it. A reply with no one waiting (it arrived after the timeout)
 * is dropped, and so is one posted by a worker other than the request's own:
 * a function's code must not be able to answer someone else's request.
 */
export function settleReply(
  pending: Map<number, SettlablePending>,
  msg: WorkerMessage,
  counters: { invocationsTotal: number; invocationsError: number },
  sender: Worker,
): void {
  if (typeof msg.reqId !== "number") return;
  const request = pending.get(msg.reqId);
  if (!request || request.worker !== sender) return;
  pending.delete(msg.reqId);
  clearTimeout(request.timeout);
  counters.invocationsTotal++;
  if (msg.type === "success") {
    request.resolve({
      status: msg.status || 200,
      headers: msg.headers || {},
      body: msg.body || "",
      ...(msg.failed === true ? { failed: true } : {}),
    });
    return;
  }
  counters.invocationsError++;
  request.reject(new Error(msg.error || "worker error"));
}
