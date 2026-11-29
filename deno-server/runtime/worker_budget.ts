// EXC-336: how many per-request workers the container can hold. A worker costs
// memory (measured about 22 MB for a 200 KB bundle), and a runtime pod's limit
// is as small as 128Mi, so the cap comes from the container's own memory limit.

/** Memory one per-request worker is budgeted, a little above the measured 22 MB. */
export const WORKER_MEMORY_BYTES = 24 * 1024 * 1024;

/** The cap when the container has no memory limit to derive one from. */
export const DEFAULT_WORKER_CAP = 32;

const CGROUP_LIMIT_FILES = ["/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes"];
// cgroup v1 reports "no limit" as a number near 2^63.
const NO_LIMIT_ABOVE = 2 ** 50;

/** The byte limit a cgroup file holds; null for "max", unreadable or effectively unlimited. */
export function parseCgroupLimit(text: string | null): number | null {
  const bytes = Number(text?.trim());
  return Number.isFinite(bytes) && bytes > 0 && bytes < NO_LIMIT_ABOVE ? bytes : null;
}

/** The container's memory limit in bytes (cgroup v2, then v1), or null when there is none to read. */
export function readMemoryLimit(read: (path: string) => string = Deno.readTextFileSync): number | null {
  for (const file of CGROUP_LIMIT_FILES) {
    try {
      const limit = parseCgroupLimit(read(file));
      if (limit !== null) return limit;
    } catch (_) { /* this cgroup layout is not here */ }
  }
  return null;
}

/** What the runtime has to work with: the container limit and what it already uses. */
export function memoryBudget(read?: (path: string) => string): { limitBytes: number | null; baselineBytes: number } {
  return { limitBytes: readMemoryLimit(read), baselineBytes: Deno.memoryUsage().rss };
}

/** How many workers fit in the memory the runtime has left; at least one. */
export function requestWorkerCap(limitBytes: number | null, baselineBytes: number): number {
  if (limitBytes === null) return DEFAULT_WORKER_CAP;
  return Math.max(1, Math.floor((limitBytes - baselineBytes) / WORKER_MEMORY_BYTES));
}
