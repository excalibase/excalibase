// EXC-1298: one worker serves a function's calls. It has to stand up to many
// calls at once, a call that never ends, a crash, growing memory and a redeploy.

import { assertEquals, assertNotEquals } from "https://deno.land/std@0.224.0/assert/mod.ts";
import { makeUnsignedJwt, type RuntimeHandle, startRuntime } from "./harness.ts";
import { ReusedWorker, reuseLimits } from "../runtime/reused_worker.ts";
import { BusyError } from "../runtime/worker_slots.ts";
import { MIN_HOLD_MS, pickToLeave, UNANSWERED_HOLD_MS } from "../runtime/rotation.ts";

const NO_SANITIZE = { sanitizeOps: false, sanitizeResources: false };

// `boot` tells workers apart, `seq` counts the calls of one.
const PROBE = `
const boot = crypto.randomUUID();
let seq = 0;
const kept = [];
export default async (req) => {
  const { wait, spin, hang, crash, keep } = JSON.parse(await req.text() || "{}");
  const mine = ++seq;
  if (crash) setTimeout(() => Promise.reject(new Error("boom")), 20);
  if (hang) await new Promise(() => {});
  if (spin) for (;;) {}
  if (keep) kept.push(new Uint8Array(keep * 1024 * 1024).fill(1));
  if (wait) await new Promise((r) => setTimeout(r, wait));
  return Response.json({ boot, seq: mine, env: Deno.env.get("WHO") ?? null });
};
`;

interface Answer {
  status: number;
  retryAfter: string | null;
  body: { boot?: string; seq?: number; env?: string | null; error?: string };
}

// The status of the call: the runtime's own when it refused, else the function's.
async function call(rt: RuntimeHandle, id: string, input: unknown = {}): Promise<Answer> {
  const res = await rt.raw(`/invoke/${id}`, {
    method: "POST",
    headers: { "Content-Type": "application/json", "X-Runtime-Secret": rt.secret },
    body: JSON.stringify({ method: "POST", url: "/", headers: {}, body: JSON.stringify(input) }),
  });
  const answer = await res.json();
  if (res.status !== 200) return { status: res.status, retryAfter: res.headers.get("retry-after"), body: answer };
  return { status: answer.status, retryAfter: null, body: JSON.parse(answer.body) };
}

function reuseTest(name: string, opts: Parameters<typeof startRuntime>[0], run: (rt: RuntimeHandle) => Promise<void>) {
  Deno.test({
    name,
    async fn() {
      const rt = await startRuntime(opts);
      try {
        assertEquals((await rt.deploy("p__probe", PROBE, { WHO: "one" })).status, 201);
        await run(rt);
      } finally {
        await rt.stop();
      }
    },
    ...NO_SANITIZE,
  });
}

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

reuseTest("many calls at the same moment are all answered by one worker", {}, async (rt) => {
  const all = await Promise.all(Array.from({ length: 200 }, () => call(rt, "p__probe", { wait: 100 })));
  assertEquals(all.filter((a) => a.status !== 200), []);
  assertEquals(new Set(all.map((a) => a.body.boot)).size, 1);
  assertEquals(new Set(all.map((a) => a.body.seq)).size, 200);
});

// The calls behind are sent well after the loop began, so their own limit ends
// later than the looping call's: they must be released with it, not after.
reuseTest("a call that eats the CPU ends at its limit; calls that did not run are told to come back", { invokeTimeoutMs: 6000 }, async (rt) => {
  await call(rt, "p__probe");
  const started = performance.now();
  const spinning = call(rt, "p__probe", { spin: true });
  await sleep(3000);
  const behind = await Promise.all([call(rt, "p__probe"), call(rt, "p__probe")]);
  assertEquals(behind.map((a) => [a.status, a.retryAfter]), [[503, "1"], [503, "1"]]);
  assertEquals(performance.now() - started < 8700, true, "the calls behind waited out their own limit");
  const stuck = await spinning;
  assertEquals(stuck.status, 500);
  assertEquals(stuck.body.error?.startsWith("execution timeout"), true, stuck.body.error);
  assertEquals((await call(rt, "p__probe")).status, 200, "the function did not come back");
});

reuseTest("a call that never ends leaves the others alone and its worker is replaced", { invokeTimeoutMs: 1500 }, async (rt) => {
  const first = (await call(rt, "p__probe")).body.boot;
  const hung = call(rt, "p__probe", { hang: true });
  await sleep(200);
  assertEquals((await call(rt, "p__probe")).body.boot, first);
  assertEquals((await hung).status, 500);
  const after = await call(rt, "p__probe");
  assertEquals(after.status, 200);
  assertNotEquals(after.body.boot, first);
});

reuseTest("a crash fails the calls it had begun and the function keeps serving", {}, async (rt) => {
  const held = call(rt, "p__probe", { wait: 1000 });
  await sleep(200);
  await call(rt, "p__probe", { crash: true, wait: 200 });
  assertEquals((await held).status, 500);
  assertEquals((await call(rt, "p__probe")).status, 200);
});

reuseTest("a worker over its memory mark is replaced, and no call fails", {
  env: { EXCALIBASE_WORKER_MEMORY_MARK_BYTES: String(40 * 1024 * 1024) },
}, async (rt) => {
  const boots = new Set<string>();
  for (let i = 0; i < 12; i++) {
    const answer = await call(rt, "p__probe", { keep: 12 });
    assertEquals(answer.status, 200);
    boots.add(answer.body.boot!);
  }
  assertEquals(boots.size >= 3, true, `${boots.size} workers for 144 MB kept`);
});

reuseTest("a worker is replaced after its number of calls, once those it holds are done", {
  env: { EXCALIBASE_WORKER_MAX_CALLS: "3" },
}, async (rt) => {
  const slow = call(rt, "p__probe", { wait: 600 });
  await sleep(100);
  const two = [await call(rt, "p__probe"), await call(rt, "p__probe")];
  const last = await call(rt, "p__probe", { wait: 10 });
  const held = await slow;
  assertEquals([held.status, last.status], [200, 200]);
  assertEquals(two.map((a) => a.body.boot), [held.body.boot, held.body.boot]);
  const next = await call(rt, "p__probe");
  assertNotEquals(next.body.boot, held.body.boot);
});

reuseTest("a redeploy with a changed secret is seen by the next call; the call in flight finishes", {}, async (rt) => {
  const held = call(rt, "p__probe", { wait: 800 });
  await sleep(200);
  assertEquals((await rt.deploy("p__probe", PROBE, { WHO: "two" })).status, 201);
  const next = await call(rt, "p__probe");
  assertEquals(next.body.env, "two");
  const finished = await held;
  assertEquals([finished.status, finished.body.env], [200, "one"]);
});

reuseTest("more functions than the pool holds take turns on its slots", { maxRequestWorkers: 2 }, async (rt) => {
  const ids = ["p__a", "p__b", "p__c", "p__d", "p__e"];
  for (const id of ids) assertEquals((await rt.deploy(id, PROBE)).status, 201);
  for (const id of ids) assertEquals((await call(rt, id)).status, 200);
  const all = await Promise.all(ids.map((id) => call(rt, id, { wait: 300 })));
  assertEquals(all.map((a) => a.status), [200, 200, 200, 200, 200]);
});

reuseTest("a warm worker and a per-call function share a pool of one", { maxRequestWorkers: 1 }, async (rt) => {
  assertEquals((await rt.deploy("p__fresh", `export const isolation = "request";\n${PROBE}`)).status, 201);
  for (let i = 0; i < 3; i++) {
    assertEquals((await call(rt, "p__probe")).status, 200);
    assertEquals((await call(rt, "p__fresh")).body.seq, 1);
  }
});

reuseTest("a call still waiting its turn at a redeploy runs on the new version", {
  env: { EXCALIBASE_WORKER_MAX_IN_FLIGHT: "1" },
}, async (rt) => {
  const held = call(rt, "p__probe", { wait: 800 });
  await sleep(200);
  const waiting = call(rt, "p__probe");
  await sleep(100);
  assertEquals((await rt.deploy("p__probe", PROBE, { WHO: "two" })).status, 201);
  assertEquals((await waiting).body.env, "two");
  assertEquals((await held).body.env, "one");
});

reuseTest("a second call is answered by the same worker; isolation \"request\" gets a fresh one per call", {}, async (rt) => {
  await rt.deploy("p__warm", `export const isolation = "warm";\n${PROBE}`);
  await rt.deploy("p__fresh", `export const isolation = "request";\n${PROBE}`);
  for (const id of ["p__probe", "p__warm"]) {
    const one = await call(rt, id);
    const two = await call(rt, id);
    assertEquals([two.body.boot, two.body.seq], [one.body.boot, 2], id);
  }
  const one = await call(rt, "p__fresh");
  const two = await call(rt, "p__fresh");
  assertNotEquals(two.body.boot, one.body.boot);
  assertEquals(two.body.seq, 1);
});

reuseTest("redeploys that land together leave no worker holding the function's share", { maxRequestWorkers: 2 }, async (rt) => {
  const all = await Promise.all(["two", "three", "four"].map((who) => rt.deploy("p__probe", PROBE, { WHO: who })));
  assertEquals(all.map((r) => r.status), [201, 201, 201]);
  for (const r of all) await r.body?.cancel();
  assertEquals((await call(rt, "p__probe")).status, 200);
});

reuseTest("a delete also ends the calls still running on the version before", {}, async (rt) => {
  const held = call(rt, "p__probe", { wait: 20_000 });
  await sleep(200);
  assertEquals((await rt.deploy("p__probe", PROBE, { WHO: "two" })).status, 201);
  const started = performance.now();
  await (await rt.raw("/delete/p__probe", { method: "DELETE", headers: { "X-Runtime-Secret": rt.secret } })).body?.cancel();
  assertEquals((await held).status, 500);
  assertEquals(performance.now() - started < 5000, true, "the call waited for its own limit");
});

// The mark stays low on a small container and grows with a large one.
Deno.test("the memory mark follows the container's limit", () => {
  const mark = (limitMiB: number) =>
    reuseLimits({ get: () => undefined }, { limitBytes: limitMiB * 1048576, baselineBytes: 64 * 1048576 }).memoryMarkBytes / 1048576;
  assertEquals([mark(128), mark(256), mark(1088)], [20, 24, 128]);
});

// A call the worker never began is told to come back only once that worker can no longer run it.
Deno.test("a call not begun at its limit ends its worker at once", () => {
  const worker = { postMessage() {} } as unknown as Worker;
  let told: Error | undefined;
  const held = { timeout: 0, worker, started: true, reject: (e: Error) => { told = e; } };
  const fn = { id: "f", worker: worker as Worker | null, pending: new Map([[1, held]]) };
  const ended: Worker[] = [];
  const limits = reuseLimits({ get: () => undefined }, { limitBytes: 2 ** 29, baselineBytes: 0 });
  const reused = new ReusedWorker(fn, { end: (_id, w) => ended.push(w) }, limits);
  reused.timedOut(worker, false);
  assertEquals([ended.length, fn.worker, fn.pending.size], [1, null, 0]);
  assertEquals([told instanceof Error, told instanceof BusyError], [true, false]);
});

// Sign-in state, arguments and scheduled work of calls that run at the same time.
const WHOAMI = `
let inside = 0;
globalThis.__excalibase_default = {
  kind: "mutation",
  args: { parse: (a) => a },
  handler: async (ctx, args) => {
    const before = (await ctx.auth.getUserIdentity())?.subject ?? null;
    inside++;
    await new Promise((r) => setTimeout(r, args.wait));
    const together = inside;
    await ctx.scheduler.runAfter(1000, { moduleName: "m", exportName: "e" }, { from: args.name });
    const identity = await ctx.auth.getUserIdentity();
    return {
      name: args.name, before, together,
      after: identity?.subject ?? null,
      tenant: ctx.auth.claims?.tenant ?? null,
      own: ctx.auth.claims ? ctx.auth.claims.hasOwnProperty("tenant") : null,
    };
  },
};`;

Deno.test({
  name: "calls that overlap on one worker each keep their own sign-in, arguments and scheduled work",
  async fn() {
    const sent: string[][] = [];
    const platform = Deno.serve({ port: 0, onListen() {} }, async (req) => {
      const body = await req.json();
      if (body.ops) sent.push(body.ops.map((op: { args: { from: string } }) => op.args.from));
      return Response.json({});
    });
    const rt = await startRuntime({ v2Enabled: true, provisioningUrl: `http://127.0.0.1:${platform.addr.port}` });
    try {
      assertEquals((await rt.deploy("p__who", WHOAMI)).status, 201);
      const as = (name: string, wait: number) =>
        rt.invoke("p__who", { args: { name, wait } }, {
          Authorization: "Bearer " + makeUnsignedJwt({ sub: name, tenant: `t-${name}` }),
          "X-Excalibase-Auth-Verified": "1",
        });
      const all = await Promise.all([as("first", 700), as("second", 500), rt.invoke("p__who", { args: { name: "nobody", wait: 300 } })]);
      const [first, second, nobody] = all.map((r) => JSON.parse(r.body).data);
      for (const [answer, name] of [[first, "first"], [second, "second"]]) {
        assertEquals([answer.name, answer.before, answer.after, answer.tenant, answer.own], [name, name, name, `t-${name}`, true]);
      }
      assertEquals([nobody.name, nobody.before, nobody.after, nobody.tenant, nobody.own], ["nobody", null, null, null, null]);
      assertEquals(first.together, 3, "the calls did not overlap on one worker");
      assertEquals(sent.sort(), [["first"], ["nobody"], ["second"]]);
    } finally {
      await rt.stop();
      await platform.shutdown();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "calls that overlap on one worker each read their own request headers",
  async fn() {
    const rt = await startRuntime();
    try {
      await rt.deploy("p__h", `export default async (req) => {
        await new Promise((r) => setTimeout(r, Number(req.headers.get("x-wait"))));
        return Response.json({ who: req.headers.get("x-who") });
      };`);
      const all = await Promise.all(["a", "b", "c"].map((who, i) =>
        rt.invoke("p__h", {}, { "x-who": who, "x-wait": String(300 - i * 100) })
      ));
      assertEquals(all.map((r) => JSON.parse(r.body).who), ["a", "b", "c"]);
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

// Callers that keep a function busy: each sends its next call as soon as one is answered.
function keepBusy(rt: RuntimeHandle, id: string, callers: number, wait: number) {
  const seen: Answer[] = [];
  let on = true;
  const loops = Array.from({ length: callers }, async (_, i) => {
    await sleep(i * wait / callers);
    while (on) seen.push(await call(rt, id, { wait }));
  });
  return { seen, stop: async () => { on = false; await Promise.all(loops); } };
}

reuseTest("functions that are busy all the time give up their places to another", { maxRequestWorkers: 2 }, async (rt) => {
  for (const id of ["p__a", "p__b", "p__c"]) assertEquals((await rt.deploy(id, PROBE)).status, 201);
  const busy = [keepBusy(rt, "p__a", 3, 900), keepBusy(rt, "p__b", 3, 900)];
  await sleep(1500);
  const others = [];
  for (let i = 0; i < 4; i++) others.push((await call(rt, "p__c")).status);
  for (const b of busy) await b.stop();
  assertEquals(others, [200, 200, 200, 200]);
  assertEquals(busy.flatMap((b) => b.seen).filter((a) => a.status !== 200), []);
});

reuseTest("more busy functions than places are all answered, many calls to a worker", { maxRequestWorkers: 2 }, async (rt) => {
  const ids = ["p__a", "p__b", "p__c", "p__d", "p__e"];
  for (const id of ids) assertEquals((await rt.deploy(id, PROBE)).status, 201);
  const busy = ids.map((id) => keepBusy(rt, id, 2, 5));
  await sleep(6000);
  for (const b of busy) await b.stop();
  const all = busy.flatMap((b) => b.seen);
  assertEquals(all.filter((a) => a.status !== 200), []);
  assertEquals(busy.filter((b) => b.seen.length < 20).length, 0, `${busy.map((b) => b.seen.length)}`);
  const workers = new Set(all.map((a) => a.body.boot)).size;
  assertEquals(all.length / workers > 20, true, `${all.length} calls on ${workers} workers`);
});

Deno.test("workers leave idle first, then busy ones, those waiting for their own calls last, oldest first", () => {
  const holder = (name: string, since: number, busy: boolean, waiting = false) => ({ name, since, answered: true, lastUsed: 0, busy, waiting });
  const all = [holder("young", 900, true), holder("waits", 0, true, true), holder("busy", 100, true), holder("old", 0, true), holder("idle", 900, false)];
  assertEquals(pickToLeave(all, 9, 1000).map((h) => h.name), ["idle", "old", "busy", "waits"]);
  assertEquals(pickToLeave(all, 1, 1000).map((h) => h.name), ["idle"]);
  assertEquals(pickToLeave(all, -1, 1000), []);
  // Not answered yet: it stays past a turn, but not for as long as it likes.
  const starting = { ...holder("starting", 0, true), answered: false };
  assertEquals(pickToLeave([starting], 1, MIN_HOLD_MS), []);
  assertEquals(pickToLeave([starting], 1, UNANSWERED_HOLD_MS).length, 1);
});

// A new worker here answers its first calls only after longer than a turn lasts, as one does on a small or
// instrumented machine.
const SLOW_FIRST = `
const boot = crypto.randomUUID();
const warm = new Promise((r) => setTimeout(r, 800));
export default async () => { await warm; await new Promise((r) => setTimeout(r, 5)); return Response.json({ boot }); };
`;

reuseTest("a worker's turn counts from its first answer, not from its start", { maxRequestWorkers: 2 }, async (rt) => {
  const ids = ["p__a", "p__b", "p__c"];
  for (const id of ids) assertEquals((await rt.deploy(id, SLOW_FIRST)).status, 201);
  const busy = ids.map((id) => keepBusy(rt, id, 2, 5));
  await sleep(6000);
  for (const b of busy) await b.stop();
  const all = busy.flatMap((b) => b.seen);
  assertEquals(all.filter((a) => a.status !== 200), []);
  const workers = new Set(all.map((a) => a.body.boot)).size;
  assertEquals(all.length / workers > 20, true, `${all.length} calls on ${workers} workers`);
});

// `levels` calls deep into itself.
const SELF = `
globalThis.__excalibase_default = {
  kind: "action",
  args: { parse: (a) => a },
  handler: async (ctx, { levels, wide }) => {
    if (levels === 0) return 1;
    const next = () => ctx.runAction({ moduleName: "self", exportName: "default" }, { levels: levels - 1, wide: 1 });
    const all = await Promise.all(Array.from({ length: wide ?? 1 }, next));
    return all.reduce((sum, n) => sum + n, 0);
  },
};`;

for (const [name, env] of [
  ["its turns are all taken", { EXCALIBASE_WORKER_MAX_IN_FLIGHT: "2" }],
  ["its worker is due to be replaced", { EXCALIBASE_WORKER_MAX_CALLS: "1" }],
] as const) {
  Deno.test({
    name: `a function calls itself when ${name}`,
    async fn() {
      const rt = await startRuntime({ v2Enabled: true, maxRequestWorkers: 2, env });
      try {
        assertEquals((await rt.deploy("p__self", SELF)).status, 201);
        const started = performance.now();
        const all = await Promise.all([1, 2].map(() => rt.invoke("p__self", { args: { levels: 3 } })));
        assertEquals(all.map((r) => r.body), ['{"data":1}', '{"data":1}']);
        const wide = await rt.invoke("p__self", { args: { levels: 1, wide: 8 } });
        assertEquals(wide.body, '{"data":8}');
        // Calls made by calls are bounded too: past the turns and their queue they are refused.
        if ("EXCALIBASE_WORKER_MAX_IN_FLIGHT" in env) {
          assertEquals((await rt.invoke("p__self", { args: { levels: 1, wide: 40 } })).status, 503);
        }
        assertEquals(performance.now() - started < 8000, true, "a call waited for a turn its caller held");
      } finally {
        await rt.stop();
      }
    },
    ...NO_SANITIZE,
  });
}

reuseTest("a call waiting for a worker to start at a redeploy runs on the new version", { warmIdleTtlMs: 300 }, async (rt) => {
  const slowStart = `await new Promise((r) => setTimeout(r, 1500));\n${PROBE}`;
  assertEquals((await rt.deploy("p__probe", slowStart, { WHO: "one" })).status, 201);
  await sleep(900);
  const waiting = call(rt, "p__probe");
  await sleep(200);
  assertEquals((await rt.deploy("p__probe", PROBE, { WHO: "two" })).status, 201);
  const answer = await waiting;
  assertEquals([answer.status, answer.body.env], [200, "two"]);
});

reuseTest("a call with isolation \"request\" that waited through a redeploy runs the new version", { maxRequestWorkers: 1 }, async (rt) => {
  const fresh = `export const isolation = "request";\n${PROBE}`;
  assertEquals((await rt.deploy("p__fresh", fresh, { WHO: "one" })).status, 201);
  const held = call(rt, "p__fresh", { wait: 2000 });
  await sleep(300);
  const waiting = call(rt, "p__fresh");
  await sleep(300);
  assertEquals((await rt.deploy("p__fresh", fresh, { WHO: "two" })).status, 201);
  assertEquals((await waiting).body.env, "two");
  assertEquals((await held).body.env, "one");
});

// `p__a` calls `p__b`, which calls `p__c`: each needs a place of its own.
const link = (next: string | null) => `globalThis.__excalibase_default = {
  kind: "action",
  args: { parse: (a) => a },
  handler: async (ctx) => ${next ? `await ctx.runAction({ moduleName: "${next}", exportName: "default" }, {})` : `"done"`},
};`;

Deno.test({
  name: "a chain that finds no free place is answered 503 with a retry hint",
  async fn() {
    const rt = await startRuntime({ v2Enabled: true, maxRequestWorkers: 2 });
    try {
      for (const [id, next] of [["p__a", "b"], ["p__b", "c"], ["p__c", null]] as const) {
        assertEquals((await rt.deploy(id, link(next))).status, 201);
      }
      const res = await rt.invoke("p__a", { args: {} });
      assertEquals([res.status, res.headers["retry-after"]], [503, "1"]);
      assertEquals(res.body.includes("runtime busy"), true, res.body);
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

reuseTest("a function whose module alone is over the memory mark keeps its worker", { memoryLimitBytes: 128 * 1024 * 1024 }, async (rt) => {
  const big = `const table = new Uint8Array(30 * 1048576).fill(1);\n${PROBE}`;
  assertEquals((await rt.deploy("p__big", big)).status, 201);
  const boots = new Set<string>();
  for (let i = 0; i < 6; i++) boots.add((await call(rt, "p__big")).body.boot!);
  assertEquals(boots.size, 1);
});

Deno.test("a worker is judged by the mark, or by what it held once loaded and a little more", () => {
  const limits = reuseLimits({ get: () => undefined }, { limitBytes: 128 * 1048576, baselineBytes: 64 * 1048576 });
  const retired = (loaded: number, later: number) => {
    const worker = {} as Worker;
    const fn = { id: "f", worker: worker as Worker | null, pending: new Map() };
    const reused = new ReusedWorker(fn, { end: () => {} }, limits);
    reused.memory(worker, loaded * 1048576);
    reused.memory(worker, later * 1048576);
    return fn.worker === null;
  };
  assertEquals([retired(12, 19), retired(12, 21), retired(39, 42), retired(39, 44)], [false, true, false, true]);
});
