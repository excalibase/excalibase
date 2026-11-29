// EXC-336: a function that starts a worker per request must not let a burst
// start an unbounded number of them. WorkerSlots caps how many run at once;
// later requests wait their turn, in order, up to a deadline.
export class WorkerSlots {
  private held = 0;
  private readonly waiters: Array<() => void> = [];

  constructor(private readonly limit: number) {}

  get inUse(): number {
    return this.held;
  }

  acquire(waitMs: number): Promise<void> {
    if (this.held < this.limit) {
      this.held++;
      return Promise.resolve();
    }
    return new Promise<void>((resolve, reject) => {
      const grant = () => {
        clearTimeout(timer);
        resolve();
      };
      const timer = setTimeout(() => {
        const at = this.waiters.indexOf(grant);
        if (at >= 0) this.waiters.splice(at, 1);
        reject(new Error("runtime busy: no free worker slot, try again"));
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
