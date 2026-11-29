// EXC-336: the workers started for single requests. A function that is not
// warm gets one per invocation; this tracks them so a burst cannot start an
// unbounded number, and so deleting a function can stop the ones in flight.
import { type BootedWorker, terminateQuietly, type WorkerSpec } from "./worker_boot.ts";
import { WorkerSlots } from "./worker_slots.ts";

export class RequestWorkers {
  private readonly slots: WorkerSlots;
  private readonly byOwner = new Map<string, Set<Worker>>();

  constructor(
    limit: number,
    private readonly waitMs: number,
    private readonly boot: (spec: WorkerSpec) => Promise<BootedWorker>,
  ) {
    this.slots = new WorkerSlots(limit);
  }

  /**
   * Start a worker for one request of `owner`, waiting for a free slot. `wire`
   * gives it the function's permanent message and error handlers.
   */
  async start(owner: string, spec: WorkerSpec, wire: (worker: Worker) => void): Promise<Worker> {
    await this.slots.acquire(this.waitMs);
    let booted: BootedWorker;
    try {
      booted = await this.boot(spec);
    } catch (err) {
      this.slots.release();
      throw err;
    }
    wire(booted.worker);
    const live = this.byOwner.get(owner) ?? new Set<Worker>();
    live.add(booted.worker);
    this.byOwner.set(owner, live);
    return booted.worker;
  }

  /**
   * The request is over: discard its worker and give the slot back. A worker
   * this pool did not start (a warm function's own, or none) is left alone.
   */
  end(owner: string, worker: Worker | null): void {
    const live = this.byOwner.get(owner);
    if (!worker || !live?.delete(worker)) return;
    if (live.size === 0) this.byOwner.delete(owner);
    terminateQuietly(worker, "request worker");
    this.slots.release();
  }

  /** Stop every worker of `owner` still running, e.g. when it is deleted. */
  stopAll(owner: string): void {
    for (const worker of [...(this.byOwner.get(owner) ?? [])]) this.end(owner, worker);
  }

  get inUse(): number {
    return this.slots.inUse;
  }
}

/** The pool the runtime uses: EXCALIBASE_MAX_REQUEST_WORKERS at once (default 32), waiting up to 10 s. */
export function createRequestWorkers(
  env: { get(name: string): string | undefined },
  boot: (spec: WorkerSpec) => Promise<BootedWorker>,
): RequestWorkers {
  const limit = Math.max(1, Number(env.get("EXCALIBASE_MAX_REQUEST_WORKERS") || "32"));
  return new RequestWorkers(Number.isFinite(limit) ? limit : 32, 10_000, boot);
}
