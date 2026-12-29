// EXC-336: a burst of calls must not start an unbounded number of workers. WorkerSlots caps how many run at once;
// later requests wait their turn, in order, up to a deadline, and only so many
// may wait at all.

/** No worker slot could be had in time; the caller should retry shortly. */
export class BusyError extends Error {
  override readonly name = "BusyError";
  readonly status = 503;
  /** code tells provisioning which refusal it is, so it can word it for the caller. */
  constructor(message: string, readonly code?: string) {
    super(message);
  }
}

/** The 503 a busy runtime answers with, or null for any other error. */
export function busyResponse(err: unknown, headers: Record<string, string>): Response | null {
  if (!(err instanceof BusyError)) return null;
  return Response.json({ error: err.message, code: err.code }, { status: 503, headers: { ...headers, "Retry-After": "1" } });
}

// Functions that call each other in a circle run out of places too, and trying again never helps them.
const NO_FREE_SLOT = "runtime busy: no free worker slot, try again. Functions that call each other in a circle " +
  "end like this too: check that no call leads back to its caller";

export class WorkerSlots {
  private held = 0;
  private readonly waiters: Array<() => void> = [];

  constructor(private readonly limit: number, private readonly maxWaiters = Infinity) {}

  get inUse(): number {
    return this.held;
  }

  get idle(): boolean {
    return this.held === 0 && this.waiters.length === 0;
  }

  get full(): boolean {
    return this.held >= this.limit;
  }

  /** How many wait for a slot. */
  get waiting(): number {
    return this.waiters.length;
  }

  /** A slot at once, or none. */
  tryAcquire(): boolean {
    if (this.full) return false;
    this.held++;
    return true;
  }

  acquire(waitMs: number): Promise<void> {
    if (this.held < this.limit) {
      this.held++;
      return Promise.resolve();
    }
    if (this.waiters.length >= this.maxWaiters) {
      return Promise.reject(new BusyError("runtime busy: too many requests waiting for a worker, try again"));
    }
    return new Promise<void>((resolve, reject) => {
      const grant = () => {
        clearTimeout(timer);
        resolve();
      };
      const timer = setTimeout(() => {
        const at = this.waiters.indexOf(grant);
        if (at >= 0) this.waiters.splice(at, 1);
        reject(new BusyError(NO_FREE_SLOT, "no_free_slot"));
      }, waitMs);
      this.waiters.push(grant);
    });
  }

  release(): void {
    const next = this.waiters.shift();
    if (next) {
      next(); // the slot passes straight to the oldest waiter
      return;
    }
    if (this.held > 0) this.held--;
  }
}
