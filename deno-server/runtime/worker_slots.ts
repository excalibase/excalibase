// EXC-336: a function that starts a worker per request must not let a burst
// start an unbounded number of them. WorkerSlots caps how many run at once;
// later requests wait their turn, in order, up to a deadline, and only so many
// may wait at all.

/** No worker slot could be had in time; the caller should retry shortly. */
export class BusyError extends Error {}

/** The 503 a busy runtime answers with, or null for any other error. */
export function busyResponse(err: unknown, headers: Record<string, string>): Response | null {
  if (!(err instanceof BusyError)) return null;
  return Response.json({ error: err.message }, { status: 503, headers: { ...headers, "Retry-After": "1" } });
}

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
        reject(new BusyError("runtime busy: no free worker slot, try again"));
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
