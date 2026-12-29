// EXC-336, EXC-1298: every worker that serves calls, the kept one of a function
// and the one of a single call, is counted here, so a burst cannot start an
// unbounded number, one function cannot take every slot, and deleting a
// function can stop the ones in flight or still starting.
import { requestWorkerCap } from "./worker_budget.ts";
import { type BootedWorker, terminateQuietly, type WorkerSpec } from "./worker_boot.ts";
import { WorkerSlots } from "./worker_slots.ts";
import { IDLE_GRACE_MS, MIN_HOLD_MS } from "./rotation.ts";

export class RequestWorkers {
  private readonly slots: WorkerSlots;
  private readonly byOwner = new Map<string, Set<Worker>>();
  // Per function: how many of the slots it may hold. It never gets the last one
  // while there are several, so a slow function cannot starve the others.
  private readonly ownerSlots = new Map<string, WorkerSlots>();
  // When each owner was last stopped, on this pool's clock, so a worker that was
  // still booting at that moment can tell it is no longer wanted.
  private readonly stoppedAt = new Map<string, number>();
  private clock = 0;
  // Asks up to `wanted` kept workers to give up their places; see pickToLeave.
  reclaim: (wanted: number) => void = () => {};
  // When kept workers were asked to leave for calls that are still waiting.
  private asked: number[] = [];
  private watching = false;

  constructor(
    private readonly limit: number,
    private readonly waitMs: number,
    private readonly boot: (spec: WorkerSpec) => Promise<BootedWorker>,
    private readonly share = limit,
    private readonly maxQueued = limit * 4,
  ) {
    this.slots = new WorkerSlots(limit, maxQueued);
  }

  /**
   * Start a worker for one request of `owner`, waiting for a free slot. `wire`
   * gives it the function's permanent message and error handlers.
   */
  async start(owner: string, spec: WorkerSpec, wire: (worker: Worker) => void): Promise<Worker> {
    const startedAt = this.clock;
    const own = this.slotsOf(owner);
    await own.acquire(this.waitMs).catch((err) => {
      this.forgetIfIdle(owner);
      throw err;
    });
    try {
      const slot = this.slots.acquire(this.waitMs);
      this.watchWaiting();
      await slot;
    } catch (err) {
      this.giveBack(owner, false);
      throw err;
    }
    let booted: BootedWorker;
    try {
      booted = await this.boot(spec);
    } catch (err) {
      this.giveBack(owner);
      throw err;
    }
    if ((this.stoppedAt.get(owner) ?? -1) >= startedAt) {
      terminateQuietly(booted.worker, "worker of a deleted function");
      this.giveBack(owner);
      throw new Error(`function deleted: ${owner}`);
    }
    wire(booted.worker);
    this.track(owner, booted.worker);
    return booted.worker;
  }

  /** With no slot free, ask for a kept worker to be stopped, for a boot that takes no slot. */
  makeRoom(): void {
    if (this.slots.full) this.reclaim(1);
  }

  // While calls wait for a slot, kept workers are asked to leave, one for each.
  private watchWaiting(): void {
    if (this.watching || this.slots.waiting === 0) return;
    this.watching = true;
    const look = () => {
      if (this.slots.waiting === 0) {
        this.asked = [];
        this.watching = false;
        return;
      }
      const now = Date.now();
      // One asked a while ago and still finishing its calls no longer holds back another.
      this.asked = this.asked.filter((at) => now - at < MIN_HOLD_MS);
      this.reclaim(this.slots.waiting - this.asked.length);
      setTimeout(look, IDLE_GRACE_MS);
    };
    look();
  }

  /** A kept worker was asked to leave for a waiting call. */
  noteAsked(): void {
    if (this.slots.waiting > 0) this.asked.push(Date.now());
  }

  /** Count a worker booted elsewhere (at deploy) if there is room for it now. */
  adopt(owner: string, worker: Worker): boolean {
    const own = this.slotsOf(owner);
    if (own.full || !this.slots.tryAcquire()) {
      this.forgetIfIdle(owner);
      return false;
    }
    own.tryAcquire();
    this.track(owner, worker);
    return true;
  }

  private track(owner: string, worker: Worker): void {
    const live = this.byOwner.get(owner) ?? new Set<Worker>();
    live.add(worker);
    this.byOwner.set(owner, live);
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
    this.giveBack(owner);
  }

  /** Stop every worker of `owner`, running or still starting, e.g. when it is deleted. */
  stopAll(owner: string): void {
    if (this.ownerSlots.has(owner)) this.stoppedAt.set(owner, this.clock++);
    for (const worker of this.byOwner.get(owner) ?? []) this.end(owner, worker);
  }

  get inUse(): number {
    return this.slots.inUse;
  }

  private slotsOf(owner: string): WorkerSlots {
    let own = this.ownerSlots.get(owner);
    if (!own) {
      own = new WorkerSlots(this.share, this.maxQueued);
      this.ownerSlots.set(owner, own);
    }
    return own;
  }

  private giveBack(owner: string, globalHeld = true): void {
    if (globalHeld) {
      this.slots.release();
      // A place came free: one asking has been answered.
      this.asked.shift();
    }
    this.ownerSlots.get(owner)?.release();
    this.forgetIfIdle(owner);
  }

  private forgetIfIdle(owner: string): void {
    if (!this.ownerSlots.get(owner)?.idle) return;
    this.ownerSlots.delete(owner);
    this.stoppedAt.delete(owner);
  }
}

/**
 * The pool the runtime uses. The cap is how many workers the container's memory
 * holds, unless EXCALIBASE_MAX_REQUEST_WORKERS sets it; requests wait up to 10 s
 * for a slot, and at most EXCALIBASE_MAX_QUEUED_REQUESTS (default 4 per slot) wait.
 */
export function createRequestWorkers(
  env: { get(name: string): string | undefined },
  boot: (spec: WorkerSpec) => Promise<BootedWorker>,
  memory: { limitBytes: number; baselineBytes: number },
): RequestWorkers {
  const asked = Number(env.get("EXCALIBASE_MAX_REQUEST_WORKERS"));
  const limit = Number.isFinite(asked) && asked >= 1
    ? Math.floor(asked)
    : requestWorkerCap(memory.limitBytes, memory.baselineBytes);
  const queued = Number(env.get("EXCALIBASE_MAX_QUEUED_REQUESTS"));
  const maxQueued = Number.isFinite(queued) && queued >= 1 ? Math.floor(queued) : limit * 4;
  const mib = (bytes: number) => Math.round(bytes / (1024 * 1024));
  console.log(`[runtime] room for ${limit} workers (memory limit ${mib(memory.limitBytes)} MiB, ${mib(memory.baselineBytes)} MiB used at start)`);
  return new RequestWorkers(limit, 10_000, boot, Math.max(1, limit - 1), maxQueued);
}
