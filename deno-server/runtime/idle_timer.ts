// EXC-339: a warm worker nobody has used for a while is given up, so an idle
// function does not hold its memory until the pod restarts.
import { positiveNumber } from "./worker_budget.ts";

/**
 * Ten minutes: a worker costs about 22 MB while a boot costs 30 to 45 ms, so
 * a function called every few minutes stays warm and one left alone for a
 * coffee break does not hold memory for the rest of the day.
 */
export const DEFAULT_WARM_IDLE_TTL_MS = 600_000;

/** The longest delay setTimeout takes; a longer one wraps to 1 ms and fires at once. */
export const MAX_TIMER_DELAY_MS = 2 ** 31 - 1;

/** The TTL from the environment; 0 turns eviction off, anything else that is not a positive number is an error. */
export function warmIdleTtlMs(env: { get(name: string): string | undefined }): number {
  const name = "EXCALIBASE_WARM_IDLE_TTL_MS";
  const raw = env.get(name);
  if (raw !== undefined && raw !== "" && Number(raw) === 0) return 0;
  return positiveNumber(raw, DEFAULT_WARM_IDLE_TTL_MS, name);
}

export interface IdleTimer {
  /** Arms the timer, or restarts a full TTL; used on boot and on every sign of life. */
  start(): void;
  touch(): void;
  cancel(): void;
}

/**
 * Calls `evict` once nothing has happened for `ttlMs` and `isBusy` is false.
 * A busy worker is looked at again a TTL later, never evicted. The check and
 * the eviction run in one callback, so no request can slip in between.
 */
export function createIdleTimer(ttlMs: number, isBusy: () => boolean, evict: () => void): IdleTimer {
  if (ttlMs === 0) return { start() {}, touch() {}, cancel() {} };
  let handle: number | null = null;
  let lastActivity = 0;

  const arm = (delayMs: number): void => {
    // Unref'd so a pending timer never delays the process exiting.
    handle = setTimeout(onFire, Math.min(delayMs, MAX_TIMER_DELAY_MS));
    Deno.unrefTimer(handle);
  };
  const onFire = (): void => {
    handle = null;
    if (isBusy()) return arm(ttlMs);
    const idleMs = Date.now() - lastActivity;
    if (idleMs < ttlMs) return arm(ttlMs - idleMs);
    evict();
  };
  const cancel = (): void => {
    if (handle !== null) clearTimeout(handle);
    handle = null;
  };
  const touch = (): void => {
    lastActivity = Date.now();
  };
  return {
    start() {
      touch();
      if (handle === null) arm(ttlMs);
    },
    touch,
    cancel,
  };
}

/** The line a function's logs get when its idle warm worker is stopped, so quiet background work that stopped is explained. */
export function evictionNotice(ttlMs: number): string {
  const idle = ttlMs >= 60_000 ? `${+(ttlMs / 60_000).toFixed(1)} minutes` : `${+(ttlMs / 1000).toFixed(1)} seconds`;
  return `warm worker stopped after ${idle} idle: module state was reset and timers, intervals and open connections ended. ` +
    "Add `export const idleEviction = false` to keep it running.";
}
