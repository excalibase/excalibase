// EXC-336: which worker serves a request, and when a worker is given up on.
import type { BootedWorker, WorkerSpec } from "./worker_boot.ts";
import { terminateQuietly } from "./worker_boot.ts";
import type { RequestWorkers } from "./request_workers.ts";

interface LeasableFunction {
  id: string;
  worker: Worker | null;
  spec: WorkerSpec;
  attach: (worker: Worker) => void;
}

export interface WorkerLease {
  worker: Worker;
  release: () => void;
}

/**
 * The worker for one request: a warm function's own, or a fresh one that the
 * pool starts and takes back on release.
 */
export async function leaseWorker(
  fn: LeasableFunction,
  pool: Pick<RequestWorkers, "start" | "end">,
): Promise<WorkerLease> {
  if (fn.worker) return { worker: fn.worker, release: () => {} };
  const worker = await pool.start(fn.id, fn.spec, fn.attach);
  return { worker, release: () => pool.end(fn.id, worker) };
}

/** A warm function keeps the worker it booted; any other only needed it to validate its module. */
export function keepWhenWarm(booted: BootedWorker): Worker | null {
  if (booted.isolation === "warm") return booted.worker;
  terminateQuietly(booted.worker, "boot worker");
  return null;
}

/** After a timeout: a warm worker with nothing else pending is stuck (a loop, a deadlock) and is given up on. */
export function isStuckWarmWorker(
  fn: { worker: Worker | null; pending: Map<number, unknown> },
  worker: Worker,
): boolean {
  return fn.worker === worker && fn.pending.size === 0;
}
