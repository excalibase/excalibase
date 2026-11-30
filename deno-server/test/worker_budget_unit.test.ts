import { assertEquals, assertThrows } from "https://deno.land/std@0.224.0/assert/mod.ts";
import { memoryBudget, positiveNumber, requestWorkerCap, WORKER_MEMORY_BYTES } from "../runtime/worker_budget.ts";

const MB = 1024 * 1024;

Deno.test("a 128Mi container gets a small cap, a 512Mi one a larger one, never below 1", () => {
  const small = requestWorkerCap(128 * MB, 50 * MB);
  const large = requestWorkerCap(512 * MB, 50 * MB);
  assertEquals(small, Math.floor((78 * MB) / WORKER_MEMORY_BYTES));
  assertEquals(small <= 4, true);
  assertEquals(large > small, true);
  assertEquals(requestWorkerCap(64 * MB, 80 * MB), 1);
});

Deno.test("memoryBudget reads the limit the platform told the runtime, and the current resident size", () => {
  const told = memoryBudget({ get: () => "134217728" });
  assertEquals(told.limitBytes, 134217728);
  assertEquals(told.baselineBytes > 0, true);
});

Deno.test("memoryBudget refuses to start without a memory limit, so the cap is never a guess", () => {
  assertThrows(() => memoryBudget({ get: () => undefined }), Error, "EXCALIBASE_MEMORY_LIMIT_BYTES is required");
  assertThrows(() => memoryBudget({ get: () => "" }), Error, "EXCALIBASE_MEMORY_LIMIT_BYTES is required");
});

Deno.test("memoryBudget refuses a limit that is not a positive number instead of ignoring it", () => {
  assertThrows(() => memoryBudget({ get: () => "128Mi" }), Error, "EXCALIBASE_MEMORY_LIMIT_BYTES");
  assertThrows(() => memoryBudget({ get: () => "0" }), Error, "EXCALIBASE_MEMORY_LIMIT_BYTES");
});

Deno.test("positiveNumber takes a positive number, the default when unset, and refuses anything else", () => {
  assertEquals(positiveNumber("600", 30000, "X"), 600);
  assertEquals(positiveNumber(undefined, 30000, "X"), 30000);
  assertEquals(positiveNumber("", 30000, "X"), 30000);
  for (const bad of ["abc", "0", "-5", "Infinity"]) assertThrows(() => positiveNumber(bad, 30000, "X"), Error, "X");
});
