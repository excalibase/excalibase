import { assertEquals } from "https://deno.land/std@0.224.0/assert/mod.ts";
import { isStuckWarmWorker, keepWhenWarm, leaseWorker } from "../runtime/worker_lease.ts";
import type { WorkerSpec } from "../runtime/worker_boot.ts";

const spec = {} as WorkerSpec;
const fake = (name: string) => ({ name, terminate() { this.stopped = true; }, stopped: false }) as unknown as Worker & { stopped: boolean };

Deno.test("a warm function's lease is its own worker and releasing it stops nothing", async () => {
  const own = fake("warm");
  const calls: string[] = [];
  const pool = { start: () => Promise.reject(new Error("unused")), end: () => calls.push("end") };
  const lease = await leaseWorker({ id: "f", worker: own, spec, attach: () => {} }, pool as never);
  assertEquals(lease.worker, own);
  lease.release();
  assertEquals(calls, []);
});

Deno.test("a per-request function's lease starts a worker for it and gives it back on release", async () => {
  const started = fake("request");
  const events: string[] = [];
  const pool = {
    start: (owner: string) => { events.push(`start ${owner}`); return Promise.resolve(started); },
    end: (owner: string, worker: Worker) => events.push(`end ${owner} ${worker === started}`),
  };
  const lease = await leaseWorker({ id: "f", worker: null, spec, attach: () => {} }, pool as never);
  assertEquals(lease.worker, started);
  lease.release();
  assertEquals(events, ["start f", "end f true"]);
});

Deno.test("keepWhenWarm keeps a warm boot worker and stops any other", () => {
  const warm = fake("w");
  const cold = fake("c");
  assertEquals(keepWhenWarm({ worker: warm, isolation: "warm", metadataExports: null }), warm);
  assertEquals(warm.stopped, false);
  assertEquals(keepWhenWarm({ worker: cold, isolation: "request", metadataExports: null }), null);
  assertEquals(cold.stopped, true);
});

Deno.test("only the warm worker of a function with nothing else pending is stuck", () => {
  const warm = fake("w");
  const other = fake("o");
  assertEquals(isStuckWarmWorker({ worker: warm, pending: new Map() }, warm), true);
  assertEquals(isStuckWarmWorker({ worker: warm, pending: new Map([[1, {}]]) }, warm), false);
  assertEquals(isStuckWarmWorker({ worker: warm, pending: new Map() }, other), false);
  assertEquals(isStuckWarmWorker({ worker: null, pending: new Map() }, other), false);
});
