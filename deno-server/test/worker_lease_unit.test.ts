import { assertEquals, assertRejects } from "https://deno.land/std@0.224.0/assert/mod.ts";
import { keepWhenWarm, leaseWorker, reviveWarmWorker } from "../runtime/worker_lease.ts";
import type { WorkerSpec } from "../runtime/worker_boot.ts";

const spec = {} as WorkerSpec;
const booted = (worker: Worker, isolation: "warm" | "request") => ({ worker, isolation, metadataExports: null, cronJobs: null, evictWhenIdle: true });
const fake = (name: string) => {
  const worker = { name, stopped: false, terminate: () => { worker.stopped = true; } };
  return worker as unknown as Worker & { stopped: boolean };
};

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
  assertEquals(keepWhenWarm(booted(warm, "warm")), warm);
  assertEquals(warm.stopped, false);
  assertEquals(keepWhenWarm(booted(cold, "request")), null);
  assertEquals(cold.stopped, true);
});

const warmFn = (over: Record<string, unknown> = {}) => ({ id: "f", worker: null as Worker | null, warming: null as Promise<Worker> | null, spec, attach: () => {}, reviveFailure: null as { until: number; error: unknown } | null, ...over });

Deno.test("an evicted warm function boots one new worker for concurrent requests and keeps it", async () => {
  const fresh = fake("fresh");
  let boots = 0;
  const fn = warmFn();
  const boot = () => { boots++; return Promise.resolve(fresh); };
  const [a, b] = await Promise.all([reviveWarmWorker(fn, boot, () => true), reviveWarmWorker(fn, boot, () => true)]);
  assertEquals([a, b, fn.worker, boots], [fresh, fresh, fresh, 1]);
  assertEquals(fn.warming, null);
});

Deno.test("a worker revived for a function that was deleted meanwhile is stopped, not kept", async () => {
  const fresh = fake("fresh");
  const fn = warmFn();
  await assertRejects(() => reviveWarmWorker(fn, () => Promise.resolve(fresh), () => false), Error, "function replaced or deleted");
  assertEquals([fresh.stopped, fn.worker, fn.warming], [true, null, null]);
});

Deno.test("a worker nobody may use is handed to discard, so its slot is given back", async () => {
  const fresh = fake("fresh");
  const discarded: Worker[] = [];
  const discard = (w: Worker) => discarded.push(w);
  await assertRejects(() => reviveWarmWorker(warmFn(), () => Promise.resolve(fresh), () => false, { discard }), Error, "try again");
  assertEquals([discarded.length, discarded[0] === fresh, fresh.stopped], [1, true, false]);
});

Deno.test("a failed revive reports the error and the next request tries again", async () => {
  const fn = warmFn();
  await assertRejects(() => reviveWarmWorker(fn, () => Promise.reject(new Error("boom")), () => true), Error, "boom");
  assertEquals(fn.warming, null);
  const fresh = fake("fresh");
  assertEquals(await reviveWarmWorker(fn, () => Promise.resolve(fresh), () => true), fresh);
});

Deno.test("after a failed boot, requests fail fast for the wait and then boot again", async () => {
  let clock = 1000;
  let boots = 0;
  const failures: string[] = [];
  const fn = warmFn();
  const opts = { now: () => clock, retryAfterMs: 3000, onFailure: (err: unknown) => failures.push(String(err)) };
  const failing = () => { boots++; return Promise.reject(new Error("boom")); };
  await assertRejects(() => reviveWarmWorker(fn, failing, () => true, opts), Error, "boom");
  clock += 2999;
  await assertRejects(() => reviveWarmWorker(fn, failing, () => true, opts), Error, "boom");
  assertEquals([boots, failures.length], [1, 1]);
  clock += 1;
  const fresh = fake("fresh");
  assertEquals(await reviveWarmWorker(fn, () => Promise.resolve(fresh), () => true, opts), fresh);
  assertEquals(fn.reviveFailure, null);
});
