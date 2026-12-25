import { failPending, type FailablePending } from "./pending.ts";

// EXC-336: starting a function's worker. Used once at deploy (to validate the
// module and learn its isolation) and, for a function that is not warm, again
// for every request.

// How a function's module scope relates to the requests it serves.
//   "request" (default): a fresh worker per invocation, so nothing a request
//     leaves in a module global, in globalThis or in a cache reaches the next
//     request, whichever end user sends it.
//   "warm": one worker for the function's life; only when the function's own
//     module says `export const isolation = "warm"`. Module state is then
//     shared by every end user of the function.
export type Isolation = "request" | "warm";

// Everything needed to start another worker for the same deployed version.
export interface WorkerSpec {
  workerCode: string;
  // The worker's Deno `net` permission (the egress allowlist, or false).
  net: boolean | string[];
  // The worker's scoped `read` permission (the vendored library directory).
  read: string[];
  initTimeoutMs: number;
}

export interface BootedWorker {
  worker: Worker;
  metadataExports: unknown;
  // The scheduled jobs the loaded module declares (EXC-1258); null when they could not be read.
  cronJobs: unknown;
  isolation: Isolation;
  // False only when the module exports `idleEviction = false`; any other value is ignored, as for isolation.
  evictWhenIdle: boolean;
}

// UserCodeError is a deploy refused because of the function's own code (it
// does not load, or breaks the handler contract): the caller's 400, not ours.
export class UserCodeError extends Error {}

// WorkerInitTimeout is a worker that never answered in time. Alone it says nothing about the cause (a slow host
// and a function that waits at its top level look the same), so every caller that boots a worker for a request keeps
// its old answer. Only the deploy check turns it into the caller's 400, with deployTimeoutReason.
export class WorkerInitTimeout extends Error {
  constructor(readonly initTimeoutMs: number) {
    super("worker init timeout");
  }
}

/** What the deploy check tells the caller when the load did not finish in time: what was seen, not why. */
export function deployTimeoutReason(initTimeoutMs: number): string {
  const limit = initTimeoutMs < 1000 ? `${initTimeoutMs} ms` : `${Math.round(initTimeoutMs / 1000)} seconds`;
  return `the function did not finish loading within ${limit}, so this version was not put live. ` +
    `Its top-level code runs at every deploy, so keep it short and do not wait on the network there. ` +
    `If the cause was a slow host or a package that was not downloaded yet, deploy again.`;
}

export function terminateQuietly(worker: Worker, what: string): void {
  try {
    worker.terminate();
  } catch (terminateErr) {
    console.debug(`[runtime] terminate ${what}:`, terminateErr);
  }
}

/**
 * Boot one worker from the spec and wait for its 'ready' handshake. Resolves
 * with the worker, the v2 metadata it reported and the isolation its module
 * declared. Rejects (and terminates the worker) when the module fails to load.
 */
export async function bootWorker(spec: WorkerSpec): Promise<BootedWorker> {
  // TypeScript MIME type tells Deno to treat the blob as TS and strip type
  // annotations. Without this, user code with `req: Request` annotations
  // fails to parse as plain JS.
  const blob = new Blob([spec.workerCode], { type: "application/typescript" });
  const workerUrl = URL.createObjectURL(blob);
  const worker = new Worker(workerUrl, {
    type: "module",
    deno: {
      permissions: {
        net: spec.net,
        env: false,
        // Scoped to the vendored library directory ONLY: a path allow-list,
        // not a blanket `true`, so user code cannot read /etc/passwd or any
        // other path.
        read: spec.read,
        write: false,
        run: false,
        ffi: false,
      },
    },
  } as WorkerOptions);

  // Metadata reported during init is buffered here and forwarded after the
  // handshake so a failed HTTP callback never blocks the deploy.
  let metadataExports: unknown = null;
  let cronJobs: unknown = null;
  let isolation: Isolation = "request";
  let evictWhenIdle = true;

  await new Promise<void>((resolve, reject) => {
    const timeout = setTimeout(() => {
      // Terminate the orphan so we don't leak it on init failure.
      terminateQuietly(worker, "on init timeout");
      reject(new WorkerInitTimeout(spec.initTimeoutMs));
    }, spec.initTimeoutMs);
    worker.onmessage = (e) => {
      if (e.data?.type === "metadata") {
        metadataExports = e.data.exports;
        return;
      }
      if (e.data?.type === "cronJobs") {
        cronJobs = e.data.jobs;
        return;
      }
      if (e.data?.type === "bootError") {
        // The user module failed to load (parse error, unresolvable npm
        // specifier, etc.). The worker has posted a structured message and
        // re-thrown; onerror fires next. Rejecting with the structured text
        // gives the caller the root cause instead of "worker init error".
        clearTimeout(timeout);
        terminateQuietly(worker, "on bootError");
        reject(new UserCodeError(typeof e.data.error === "string" && e.data.error.length > 0
          ? e.data.error
          : "user module failed to load"));
        return;
      }
      if (e.data?.type === "ready") {
        clearTimeout(timeout);
        isolation = e.data.isolation === "warm" ? "warm" : "request";
        evictWhenIdle = e.data.idleEviction !== false;
        resolve();
      }
    };
    worker.onerror = (err) => {
      clearTimeout(timeout);
      terminateQuietly(worker, "on error");
      // A module-eval failure fires BOTH a bootError postMessage and onerror.
      // preventDefault() keeps the error from re-throwing on the parent
      // process, which would crash the runtime.
      err.preventDefault?.();
      reject(new Error(err.message ?? "worker init error"));
    };
  }).finally(() => URL.revokeObjectURL(workerUrl));
  return { worker, metadataExports, cronJobs, isolation, evictWhenIdle };
}

/** Give a worker the function's permanent message and error handlers. */
export function wireWorker(
  target: Worker,
  route: (event: MessageEvent) => void,
  onCrash: (crashed: Worker, event: ErrorEvent) => void,
): void {
  target.onmessage = route;
  target.onerror = (event) => onCrash(target, event);
}

/**
 * A worker crashed (an uncaught error in user code). Fail the requests it held
 * and stop it. Returns true when the function is gone with it, which is the
 * case for a warm worker (it is the function); a per-request worker takes only
 * its own request with it.
 */
export function handleWorkerCrash(
  fn: { id: string; worker: Worker | null; pending: Map<number, FailablePending> },
  crashed: Worker,
  event: ErrorEvent,
): boolean {
  const reason = event.message || "unknown";
  console.error(`[runtime] worker ${fn.id} crashed: ${reason}`);
  // Handled here: left to propagate, one tenant's uncaught async error ends the whole runtime process.
  event.preventDefault?.();
  failPending(fn.pending, new Error(`worker crashed: ${reason}`), crashed);
  terminateQuietly(crashed, "crashed worker");
  return fn.worker === crashed;
}
