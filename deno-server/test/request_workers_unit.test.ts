import { assertEquals, assertRejects } from "https://deno.land/std@0.224.0/assert/mod.ts";
import { failPending } from "../runtime/pending.ts";
import { createRequestWorkers, RequestWorkers } from "../runtime/request_workers.ts";
import { BusyError } from "../runtime/worker_slots.ts";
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
  name: "bootWorker treats anything but \"request\" as a reused worker",
  async fn() {
    const odd = await bootWorker(specFor(`self.postMessage({ type: "ready", isolation: "Request" });`));
    odd.worker.terminate();
    assertEquals(odd.isolation, "warm");
    const bare = await bootWorker(specFor(`self.postMessage({ type: "ready" });`));
    bare.worker.terminate();
    assertEquals(bare.isolation, "warm");
    const fresh = await bootWorker(specFor(`self.postMessage({ type: "ready", isolation: "request" });`));
    fresh.worker.terminate();
    assertEquals(fresh.isolation, "request");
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
  name: "createRequestWorkers reads its limit from the environment and falls back to the memory-derived cap",
  async fn() {
    const only = (value: string | undefined) => createRequestWorkers({ get: (name) => (name === "EXCALIBASE_MAX_REQUEST_WORKERS" ? value : undefined) }, bootWorker, { limitBytes: 4096 * 1024 * 1024, baselineBytes: 0 });
    const strict = only("1");
    const first = await strict.start("fn", specFor(READY), NOOP);
    const second = strict.start("fn", specFor(READY), NOOP);
    const early = await Promise.race([second.then(() => "started"), new Promise((r) => setTimeout(() => r("waiting"), 200))]);
    assertEquals(early, "waiting");
    strict.end("fn", first);
    strict.end("fn", await second);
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

Deno.test({
  name: "one owner cannot take the last slot, so another owner is served while it waits",
  async fn() {
    const pool = new RequestWorkers(2, 2000, bootWorker, 1);
    const hog = await pool.start("hog", specFor(READY), NOOP);
    const second = pool.start("hog", specFor(READY), NOOP);
    const other = await Promise.race([
      pool.start("other", specFor(READY), NOOP).then(() => "served"),
      new Promise((r) => setTimeout(() => r("starved"), 1000)),
    ]);
    assertEquals(other, "served");
    pool.end("hog", hog);
    pool.end("hog", await second);
    pool.stopAll("other");
    assertEquals(pool.inUse, 0);
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "a full wait queue refuses the next request at once as busy",
  async fn() {
    const pool = new RequestWorkers(1, 5000, bootWorker, 1, 1);
    const first = await pool.start("a", specFor(READY), NOOP);
    const queued = pool.start("a", specFor(READY), NOOP);
    await assertRejects(() => pool.start("a", specFor(READY), NOOP), BusyError, "busy");
    pool.end("a", first);
    pool.end("a", await queued);
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "stopAll stops a worker that was still starting, and its request fails",
  async fn() {
    let release: () => void = () => {};
    const gate = new Promise<void>((resolve) => (release = resolve));
    const slowBoot = async (spec: WorkerSpec) => {
      await gate;
      return bootWorker(spec);
    };
    const pool = new RequestWorkers(2, 1000, slowBoot);
    const starting = pool.start("gone", specFor(READY), NOOP);
    await new Promise((r) => setTimeout(r, 50));
    pool.stopAll("gone");
    release();
    await assertRejects(() => starting, Error, "function deleted");
    assertEquals(pool.inUse, 0);
  },
  ...NO_SANITIZE,
});

Deno.test("createRequestWorkers derives its cap from the container memory when no cap is set", async () => {
  const MB = 1024 * 1024;
  const pool = createRequestWorkers({ get: () => undefined }, bootWorker, { limitBytes: 128 * MB, baselineBytes: 56 * MB });
  const started: Worker[] = [];
  for (let i = 0; i < 3; i++) started.push(await pool.start(`fn${i}`, specFor(READY), NOOP));
  assertEquals(pool.inUse, 3);
  const fourth = pool.start("fn3", specFor(READY), NOOP);
  const early = await Promise.race([fourth.then(() => "started"), new Promise((r) => setTimeout(() => r("waiting"), 200))]);
  assertEquals(early, "waiting");
  pool.end("fn0", started[0]);
  pool.end("fn1", started[1]);
  pool.end("fn2", started[2]);
  pool.end("fn3", await fourth);
  assertEquals(pool.inUse, 0);
});

Deno.test({
  name: "bootWorker evicts idle workers unless the module reported exactly idleEviction false",
  async fn() {
    for (const [reported, expected] of [[undefined, true], [false, false], ["off", true], [0, true]] as const) {
      const booted = await bootWorker(specFor(`self.postMessage({ type: "ready", isolation: "warm", idleEviction: ${JSON.stringify(reported) ?? "undefined"} });`));
      try {
        assertEquals(booted.evictWhenIdle, expected, String(reported));
      } finally {
        booted.worker.terminate();
      }
    }
  },
  ...NO_SANITIZE,
});

Deno.test("the runtime says at start how many workers it has room for", () => {
  const said: string[] = [];
  const log = console.log;
  console.log = (line: string) => void said.push(line);
  try {
    createRequestWorkers({ get: () => undefined }, () => Promise.reject(new Error("unused")), {
      limitBytes: 192 * 1024 * 1024,
      baselineBytes: 110 * 1024 * 1024,
    });
  } finally {
    console.log = log;
  }
  assertEquals(said, ["[runtime] room for 3 workers (memory limit 192 MiB, 110 MiB used at start)"]);
});
