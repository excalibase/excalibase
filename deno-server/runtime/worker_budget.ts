// EXC-336: how many per-request workers the container can hold. A worker costs
// memory (measured about 22 MB for a 200 KB bundle), and a runtime pod's limit
// is as small as 128Mi, so the cap comes from the container's memory limit.
// Deno will not let a process read /sys or /proc, so the platform tells the
// runtime its limit in EXCALIBASE_MEMORY_LIMIT_BYTES.

/** Memory one per-request worker is budgeted, a little above the measured 22 MB. */
export const WORKER_MEMORY_BYTES = 24 * 1024 * 1024;

/** A positive number from the environment, `fallback` when unset; a set value that is not one is an error. */
export function positiveNumber(raw: string | undefined, fallback: number, name: string): number {
  if (raw === undefined || raw === "") return fallback;
  const value = Number(raw);
  if (!Number.isFinite(value) || value <= 0) throw new Error(`${name} must be a positive number, got "${raw}"`);
  return value;
}

/**
 * What the runtime has to work with: the memory limit the platform told it and
 * what it already uses. There is no default: a runtime that does not know its
 * limit cannot size its workers, so it refuses to start.
 */
export function memoryBudget(
  env: { get(name: string): string | undefined },
): { limitBytes: number; baselineBytes: number } {
  const name = "EXCALIBASE_MEMORY_LIMIT_BYTES";
  const raw = env.get(name);
  if (raw === undefined || raw === "") throw new Error(`${name} is required: the memory limit of this container, in bytes`);
  return { limitBytes: positiveNumber(raw, 0, name), baselineBytes: Deno.memoryUsage().rss };
}

/** How many workers fit in the memory the runtime has left; at least one. */
export function requestWorkerCap(limitBytes: number, baselineBytes: number): number {
  return Math.max(1, Math.floor((limitBytes - baselineBytes) / WORKER_MEMORY_BYTES));
}
