// EXC-336: which worker serves a request, and when a worker is given up on.
import type { BootedWorker, WorkerSpec } from "./worker_boot.ts";
import { terminateQuietly } from "./worker_boot.ts";
import type { RequestWorkers } from "./request_workers.ts";

interface LeasableFunction {
  id: string;
  worker: Worker | null;
  spec: WorkerSpec;
  attach: (worker: Worker) => void;
  // Set for a warm function: boots its worker again after it was evicted for being idle.
  revive?: () => Promise<Worker>;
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
  if (fn.revive) return { worker: await fn.revive(), release: () => {} };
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

export interface ReviveOptions {
  now?: () => number;
  // After a failed boot, requests get that error for this long instead of booting again.
  retryAfterMs?: number;
  onFailure?: (err: unknown) => void;
}

/**
 * EXC-339: a warm function whose idle worker was evicted gets a new one. Requests
 * that arrive while it boots share it. A function deleted or redeployed meanwhile
 * does not get it: nobody would stop it.
 */
export function reviveWarmWorker(
  fn: {
    worker: Worker | null;
    warming: Promise<Worker> | null;
    reviveFailure?: { until: number; error: unknown } | null;
    spec: WorkerSpec;
    attach: (worker: Worker) => void;
  },
  boot: (spec: WorkerSpec) => Promise<Worker>,
  isCurrent: () => boolean,
  { now = Date.now, retryAfterMs = 0, onFailure }: ReviveOptions = {},
): Promise<Worker> {
  if (fn.reviveFailure && now() < fn.reviveFailure.until) return Promise.reject(fn.reviveFailure.error);
  fn.warming ??= boot(fn.spec)
    .then((worker) => {
      if (!isCurrent()) {
        terminateQuietly(worker, "worker of a replaced function");
        throw new Error("function replaced or deleted while its worker was starting");
      }
      fn.worker = worker;
      fn.reviveFailure = null;
      fn.attach(worker);
      return worker;
    })
    .catch((err: unknown) => {
      if (retryAfterMs > 0) fn.reviveFailure = { until: now() + retryAfterMs, error: err };
      onFailure?.(err);
      throw err;
    })
    .finally(() => {
      fn.warming = null;
    });
  return fn.warming;
}
