import { assertEquals, assertRejects } from "https://deno.land/std@0.224.0/assert/mod.ts";
import { failPending } from "../runtime/pending.ts";
import { createRequestWorkers, RequestWorkers } from "../runtime/request_workers.ts";
import { bootWorker, handleWorkerCrash, terminateQuietly, type WorkerSpec, wireWorker } from "../runtime/worker_boot.ts";

const NO_SANITIZE = { sanitizeOps: false, sanitizeResources: false };
const NOOP = () => {};

function specFor(body: string): WorkerSpec {
  return { workerCode: body, net: false, read: [], initTimeoutMs: 3000 };
}
const READY = `self.postMessage({ type: "ready", isolation: "warm" });`;

Deno.test({
  name: "bootWorker resolves with the isolation and metadata the worker reports",
  async fn() {
    const booted = await bootWorker(specFor(`
      self.postMessage({ type: "metadata", exports: [{ name: "default", kind: "query" }] });
      self.postMessage({ type: "ready", isolation: "warm" });`));
    try {
      assertEquals(booted.isolation, "warm");
      assertEquals(booted.metadataExports, [{ name: "default", kind: "query" }]);
    } finally {
      booted.worker.terminate();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "bootWorker treats anything but \"warm\" as per-request isolation",
  async fn() {
    const booted = await bootWorker(specFor(`self.postMessage({ type: "ready", isolation: "Warm" });`));
    booted.worker.terminate();
    assertEquals(booted.isolation, "request");
    const bare = await bootWorker(specFor(`self.postMessage({ type: "ready" });`));
    bare.worker.terminate();
    assertEquals(bare.isolation, "request");
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "bootWorker rejects with the worker's own text when its module reports a boot error",
  async fn() {
    await assertRejects(
      () => bootWorker(specFor(`self.postMessage({ type: "bootError", error: "bad import" });`)),
      Error,
      "bad import",
    );
    await assertRejects(
      () => bootWorker(specFor(`self.postMessage({ type: "bootError" });`)),
      Error,
      "user module failed to load",
    );
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "bootWorker rejects when the module throws, and when it never answers",
  async fn() {
    await assertRejects(() => bootWorker(specFor(`throw new Error("exploded at boot");`)), Error, "exploded at boot");
    await assertRejects(
      () => bootWorker({ ...specFor(`/* silent */`), initTimeoutMs: 100 }),
      Error,
      "worker init timeout",
    );
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "RequestWorkers hands out a worker per start and takes the slot back on end",
  async fn() {
    const pool = new RequestWorkers(1, 50, bootWorker);
    const first = await pool.start("fn", specFor(READY), NOOP);
    assertEquals(pool.inUse, 1);
    await assertRejects(() => pool.start("fn", specFor(READY), NOOP), Error, "busy");
    pool.end("fn", first);
    assertEquals(pool.inUse, 0);
    const second = await pool.start("fn", specFor(READY), NOOP);
    assertEquals(second === first, false);
    pool.end("fn", second);
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "a worker that fails to boot gives its slot back",
  async fn() {
    const pool = new RequestWorkers(1, 50, bootWorker);
    await assertRejects(() => pool.start("fn", specFor(`throw new Error("nope");`), NOOP), Error, "nope");
    assertEquals(pool.inUse, 0);
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "stopAll ends every worker of one owner and no other; ending twice frees one slot",
  async fn() {
    const pool = new RequestWorkers(4, 50, bootWorker);
    const a1 = await pool.start("a", specFor(READY), NOOP);
    await pool.start("a", specFor(READY), NOOP);
    const b1 = await pool.start("b", specFor(READY), NOOP);
    pool.stopAll("a");
    assertEquals(pool.inUse, 1);
    pool.end("a", a1);
    assertEquals(pool.inUse, 1);
    pool.end("b", b1);
    assertEquals(pool.inUse, 0);
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "start wires the worker before handing it out; ending no worker is a no-op",
  async fn() {
    const pool = new RequestWorkers(1, 50, bootWorker);
    const wired: Worker[] = [];
    const worker = await pool.start("fn", specFor(READY), (w) => wired.push(w));
    assertEquals(wired, [worker]);
    pool.end("fn", null);
    assertEquals(pool.inUse, 1);
    pool.end("fn", worker);
    assertEquals(pool.inUse, 0);
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "createRequestWorkers reads its limit from the environment and falls back to 32",
  async fn() {
    const only = (value: string | undefined) => createRequestWorkers({ get: () => value }, bootWorker);
    const strict = only("1");
    await strict.start("fn", specFor(READY), NOOP);
    const second = strict.start("fn", specFor(READY), NOOP);
    const early = await Promise.race([second.then(() => "started"), new Promise((r) => setTimeout(() => r("waiting"), 200))]);
    assertEquals(early, "waiting");
    strict.stopAll("fn");
    await second;
    strict.stopAll("fn");
    for (const bad of [undefined, "", "abc"]) {
      const pool = only(bad);
      for (let i = 0; i < 3; i++) await pool.start("fn", specFor(READY), NOOP);
      assertEquals(pool.inUse, 3, `limit for ${bad}`);
      pool.stopAll("fn");
    }
  },
  ...NO_SANITIZE,
});

Deno.test("failPending fails and forgets only the named worker's requests", () => {
  const mine = {} as Worker;
  const theirs = {} as Worker;
  const failed: string[] = [];
  const entry = (name: string, worker: Worker) => ({ timeout: 0, worker, reject: (e: Error) => failed.push(`${name}:${e.message}`) });
  const pending = new Map([[1, entry("a", mine)], [2, entry("b", theirs)], [3, entry("c", mine)]]);
  failPending(pending, new Error("crashed"), mine);
  assertEquals(failed, ["a:crashed", "c:crashed"]);
  assertEquals([...pending.keys()], [2]);
  failPending(pending, new Error("deleted"));
  assertEquals(failed.slice(2), ["b:deleted"]);
  assertEquals(pending.size, 0);
});

Deno.test("terminateQuietly swallows a worker that refuses to stop", () => {
  const stubborn = { terminate: () => { throw new Error("already gone"); } } as unknown as Worker;
  terminateQuietly(stubborn, "test worker");
});

Deno.test("wireWorker routes messages and tells onCrash which worker failed", () => {
  const target = {} as Worker;
  const route = () => {};
  const crashes: Array<[Worker, string]> = [];
  wireWorker(target, route, (crashed, event) => crashes.push([crashed, event.message]));
  assertEquals(target.onmessage, route);
  target.onerror?.({ message: "boom" } as ErrorEvent);
  assertEquals(crashes, [[target, "boom"]]);
});

Deno.test("handleWorkerCrash fails that worker's requests; only a warm worker takes the function with it", () => {
  const warm = { terminate() {} } as unknown as Worker;
  const other = { terminate() {} } as unknown as Worker;
  const failed: string[] = [];
  const pending = new Map([
    [1, { timeout: 0, worker: warm, reject: (e: Error) => failed.push(e.message) }],
    [2, { timeout: 0, worker: other, reject: (e: Error) => failed.push(e.message) }],
  ]);
  const prevented: boolean[] = [];
  const event = { message: "boom", preventDefault: () => prevented.push(true) } as unknown as ErrorEvent;
  assertEquals(handleWorkerCrash({ id: "p__f", worker: other, pending }, warm, event), false);
  assertEquals(failed, ["worker crashed: boom"]);
  assertEquals([...pending.keys()], [2]);
  assertEquals(prevented, [true]);
  assertEquals(handleWorkerCrash({ id: "p__f", worker: other, pending }, other, { message: "" } as ErrorEvent), true);
  assertEquals(failed[1], "worker crashed: unknown");
});
