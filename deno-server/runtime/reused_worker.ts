// EXC-1298: a function's worker serves its calls one after another and side by
// side. This says when that worker is given up: after too many calls, at a
// memory mark, when it stops answering, when it crashes and on a redeploy.
import { positiveNumber } from "./worker_budget.ts";
import { BusyError, WorkerSlots } from "./worker_slots.ts";

export interface ReuseLimits {
  /** Calls one worker answers before a new one takes over. */
  maxCalls: number;
  /** Heap and buffers of one worker above which a new one takes over. */
  memoryMarkBytes: number;
  /** Calls one worker holds at once; more wait their turn. */
  maxInFlight: number;
  /** How long a worker has to answer a ping before it is taken as stuck. */
  pingMs: number;
}

// Under the 24 MiB a worker is budgeted: calls side by side add their memory to it.
const MIN_MEMORY_MARK_BYTES = 20 * 1024 * 1024;

// How far a worker may grow past what its loaded module holds, when that alone
// is near or over the mark. Small on purpose: every worker's share adds up.
const HEADROOM_BYTES = 4 * 1024 * 1024;

export function reuseLimits(
  env: { get(name: string): string | undefined },
  memory: { limitBytes: number; baselineBytes: number },
): ReuseLimits {
  const read = (name: string, fallback: number) => positiveNumber(env.get(name), fallback, name);
  // An eighth of what a large container has to spare. Kept low on a small one:
  // a worker is only looked at between calls.
  const share = Math.floor((memory.limitBytes - memory.baselineBytes) / 8);
  return {
    maxCalls: read("EXCALIBASE_WORKER_MAX_CALLS", 10_000),
    memoryMarkBytes: read("EXCALIBASE_WORKER_MEMORY_MARK_BYTES", Math.max(MIN_MEMORY_MARK_BYTES, share)),
    maxInFlight: read("EXCALIBASE_WORKER_MAX_IN_FLIGHT", 64),
    pingMs: 2_000,
  };
}

export interface ReusedPending {
  timeout: number;
  worker: Worker;
  reject: (error: Error) => void;
  /** Set when the worker says it has begun the call. */
  started?: boolean;
}

interface Host {
  id: string;
  worker: Worker | null;
  pending: Map<number, ReusedPending>;
}

interface Pool {
  end(owner: string, worker: Worker): void;
}

// A crash is told apart from the messages sent before it; this lets those land.
const CRASH_SETTLE_MS = 100;

const NOT_RUN = "runtime busy: the function's worker was restarted before this call ran, try again";

export class ReusedWorker {
  // Turns by nesting depth, so that a call made by a call never waits for a turn
  // its caller holds. The depth limit bounds how many there can be.
  private readonly byDepth = new Map<number, WorkerSlots>();
  private readonly calls = new WeakMap<Worker, number>();
  private readonly draining = new Set<Worker>();
  private readonly loaded = new WeakMap<Worker, number>();
  private readonly pings = new Map<Worker, ReturnType<typeof setTimeout>>();

  constructor(private readonly fn: Host, private readonly pool: Pool, private readonly limits: ReuseLimits) {}

  /** Turns for calls on the one worker; `depth` 0 is a call from outside. */
  turns(depth: number): WorkerSlots {
    let turns = this.byDepth.get(depth);
    if (!turns) {
      turns = new WorkerSlots(this.limits.maxInFlight, this.limits.maxInFlight * 4);
      this.byDepth.set(depth, turns);
    }
    return turns;
  }

  /** No new calls go to `worker`; it is stopped once those it holds are done. */
  retire(worker: Worker): void {
    if (this.fn.worker === worker) this.fn.worker = null;
    this.draining.add(worker);
    this.endIfDrained(worker);
  }

  /** A call on `worker` is over, however it ended. */
  settled(worker: Worker): void {
    const calls = (this.calls.get(worker) ?? 0) + 1;
    this.calls.set(worker, calls);
    if (calls >= this.limits.maxCalls) this.retire(worker);
    else this.endIfDrained(worker);
  }

  /** The worker's own report of what it holds; the first one is from before its first call. */
  memory(worker: Worker, bytes: unknown): void {
    if (typeof bytes !== "number") return;
    const loaded = this.loaded.get(worker) ?? bytes;
    this.loaded.set(worker, loaded);
    // Replacing a worker whose module alone fills the mark would free nothing.
    if (bytes > Math.max(this.limits.memoryMarkBytes, loaded + HEADROOM_BYTES) && this.fn.worker === worker) {
      console.warn(`[runtime] ${this.fn.id}: worker holds ${Math.round(bytes / 1048576)} MB, starting a new one`);
      this.retire(worker);
    }
  }

  /**
   * A call ran out of time and its worker is given up. One that never began the
   * call has been blocked for the whole limit and is stopped now, so that the
   * call cannot run after its caller was told it did not.
   */
  timedOut(worker: Worker, began: boolean): void {
    if (!began) return this.kill(worker, new Error("the function's worker stopped answering"));
    this.retire(worker);
    if (!this.draining.has(worker) || this.pings.has(worker)) return;
    this.pings.set(worker, setTimeout(() => {
      console.error(`[runtime] terminating stuck worker ${this.fn.id}`);
      this.kill(worker, new Error("the function's worker stopped answering"));
    }, this.limits.pingMs));
    worker.postMessage({ type: "ping" });
  }

  pong(worker: Worker): void {
    clearTimeout(this.pings.get(worker));
    this.pings.delete(worker);
  }

  crashed(worker: Worker, error: Error): void {
    if (this.fn.worker === worker) this.fn.worker = null;
    setTimeout(() => this.kill(worker, error), CRASH_SETTLE_MS);
  }

  /** Stop `worker` now. Calls it had begun fail; the others did not run and are told to come back. */
  private kill(worker: Worker, error: Error): void {
    if (this.fn.worker === worker) this.fn.worker = null;
    for (const [reqId, call] of this.fn.pending) {
      if (call.worker !== worker) continue;
      this.fn.pending.delete(reqId);
      clearTimeout(call.timeout);
      call.reject(call.started ? error : new BusyError(NOT_RUN));
    }
    this.end(worker);
  }

  private endIfDrained(worker: Worker): void {
    if (!this.draining.has(worker)) return;
    for (const call of this.fn.pending.values()) {
      if (call.worker === worker) return;
    }
    this.end(worker);
  }

  private end(worker: Worker): void {
    this.pong(worker);
    this.draining.delete(worker);
    this.pool.end(this.fn.id, worker);
  }
}
