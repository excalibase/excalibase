// EXC-1298: which kept workers give up their place when a call waits for one.

/** A worker in use keeps its place at least this long, so that it does not boot again for every call. */
export const MIN_HOLD_MS = 500;
/** A worker with no call for this long may be asked to leave at once, whatever its age. */
export const IDLE_GRACE_MS = 50;

export interface Holder {
  /** When this worker took its place. */
  since: number;
  lastUsed: number;
  busy: boolean;
  /** One of its calls waits for a call it made itself, so it may not finish soon. */
  waiting: boolean;
}

const rank = (h: Holder) => h.waiting ? 2 : Number(h.busy);

/** Up to `wanted` of the holders that may leave now: idle ones first, then those that held a place longest. */
export function pickToLeave<T extends Holder>(holders: T[], wanted: number, now: number): T[] {
  return holders
    .filter((h) => now - h.since >= MIN_HOLD_MS || (!h.busy && now - h.lastUsed >= IDLE_GRACE_MS))
    .sort((a, b) => rank(a) - rank(b) || a.since - b.since)
    .slice(0, Math.max(0, wanted));
}
