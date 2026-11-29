import { assertEquals } from "https://deno.land/std@0.224.0/assert/mod.ts";
import { memoryBudget, parseCgroupLimit, readMemoryLimit, requestWorkerCap, WORKER_MEMORY_BYTES } from "../runtime/worker_budget.ts";

const MB = 1024 * 1024;

Deno.test("parseCgroupLimit reads a byte count and treats max or an absurd value as no limit", () => {
  assertEquals(parseCgroupLimit("134217728\n"), 134217728);
  assertEquals(parseCgroupLimit("max\n"), null);
  assertEquals(parseCgroupLimit("9223372036854771712"), null);
  assertEquals(parseCgroupLimit("garbage"), null);
  assertEquals(parseCgroupLimit(null), null);
});

Deno.test("readMemoryLimit prefers cgroup v2, falls back to v1, and is null when neither is readable", () => {
  const files: Record<string, string> = { "/sys/fs/cgroup/memory.max": "268435456" };
  const read = (path: string) => {
    if (path in files) return files[path];
    throw new Error("not found");
  };
  assertEquals(readMemoryLimit(read), 268435456);
  delete files["/sys/fs/cgroup/memory.max"];
  files["/sys/fs/cgroup/memory/memory.limit_in_bytes"] = "134217728";
  assertEquals(readMemoryLimit(read), 134217728);
  delete files["/sys/fs/cgroup/memory/memory.limit_in_bytes"];
  assertEquals(readMemoryLimit(read), null);
});

Deno.test("a 128Mi container gets a small cap, a 512Mi one a larger one, never below 1", () => {
  const small = requestWorkerCap(128 * MB, 50 * MB);
  const large = requestWorkerCap(512 * MB, 50 * MB);
  assertEquals(small, Math.floor((78 * MB) / WORKER_MEMORY_BYTES));
  assertEquals(small <= 4, true);
  assertEquals(large > small, true);
  assertEquals(requestWorkerCap(64 * MB, 80 * MB), 1);
});

Deno.test("with no memory limit the cap is the default of 32", () => {
  assertEquals(requestWorkerCap(null, 50 * MB), 32);
});

Deno.test("memoryBudget reports the current resident size as the baseline", () => {
  const budget = memoryBudget(() => "134217728");
  assertEquals(budget.limitBytes, 134217728);
  assertEquals(budget.baselineBytes > 0, true);
});
