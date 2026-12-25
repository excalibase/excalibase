// EXC-336, EXC-1298 — a function's worker serves its calls one after another,
// so module state stays between them. A function that exports
// `isolation = "request"` gets a fresh worker per call: nothing its module
// keeps reaches the next end user. Nothing of the platform's stays either way.

import { assertEquals, assertNotEquals } from "https://deno.land/std@0.224.0/assert/mod.ts";
import { makeUnsignedJwt, startRuntime } from "./harness.ts";

const NO_SANITIZE = { sanitizeOps: false, sanitizeResources: false };

function bearer(sub: string): Record<string, string> {
  return { Authorization: "Bearer " + makeUnsignedJwt({ sub, iss: "https://issuer.example" }) };
}

// Echoes what the module global held BEFORE this request, then stores this
// request's caller token in it: the shape of an auth-token or user-id leak.
const FRESH = `export const isolation = "request";\n`;
const STASH_HANDLER = `
let stash = null;
let calls = 0;
export default async (req) => {
  const previous = stash;
  stash = req.headers.get("authorization");
  calls++;
  return Response.json({ previous, calls });
};
`;

async function stashInvoke(rt: Awaited<ReturnType<typeof startRuntime>>, id: string, sub: string) {
  const res = await rt.invoke(id, {}, bearer(sub));
  assertEquals(res.status, 200, res.body);
  return JSON.parse(res.body) as { previous: string | null; calls: number };
}

Deno.test({
  name: "request B from another end user does not see the module global request A set",
  async fn() {
    const rt = await startRuntime();
    try {
      assertEquals((await rt.deploy("stash", FRESH + STASH_HANDLER)).status, 201);
      const a = await stashInvoke(rt, "stash", "user-a");
      const b = await stashInvoke(rt, "stash", "user-b");
      assertEquals(a.previous, null);
      assertEquals(b.previous, null, "user-b read what user-a left in module scope");
      assertEquals(b.calls, 1);
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "the same end user's second request starts clean too",
  async fn() {
    const rt = await startRuntime();
    try {
      await rt.deploy("stash", FRESH + STASH_HANDLER);
      await stashInvoke(rt, "stash", "user-a");
      assertEquals((await stashInvoke(rt, "stash", "user-a")).previous, null);
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "overlapping requests from two end users do not share module state",
  async fn() {
    const rt = await startRuntime();
    try {
      await rt.deploy("slow", FRESH + `
        let owner = null;
        export default async (req) => {
          const seenAtStart = owner;
          owner = req.headers.get("authorization");
          await new Promise((r) => setTimeout(r, 300));
          return Response.json({ seenAtStart, ownerAtEnd: owner, mine: req.headers.get("authorization") });
        };
      `);
      const [a, b] = await Promise.all([
        rt.invoke("slow", {}, bearer("user-a")),
        rt.invoke("slow", {}, bearer("user-b")),
      ]);
      for (const res of [a, b]) {
        const body = JSON.parse(res.body);
        assertEquals(body.seenAtStart, null);
        assertEquals(body.ownerAtEnd, body.mine, "another request overwrote this request's module state");
      }
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "a v2 handler's module global does not reach the next end user",
  async fn() {
    const rt = await startRuntime({ v2Enabled: true });
    try {
      await rt.deploy("v2stash", FRESH + `
        let leaked = null;
        globalThis.__excalibase_default = {
          kind: "query",
          args: { parse: (a) => a },
          handler: async (ctx, _args) => {
            const previous = leaked;
            leaked = (await ctx.auth.getUserIdentity())?.subject ?? null;
            return { previous };
          },
        };
      `);
      const opts = (sub: string) => ({ ...bearer(sub), "X-Excalibase-Auth-Verified": "1" });
      await rt.invoke("v2stash", { args: {} }, opts("user-a"));
      const b = await rt.invoke("v2stash", { args: {} }, opts("user-b"));
      assertEquals(JSON.parse(b.body).data.previous, null);
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "isolation = \"warm\" keeps module state between requests, as saying nothing does",
  async fn() {
    const rt = await startRuntime();
    try {
      await rt.deploy("warm", `export const isolation = "warm";\n${STASH_HANDLER}`);
      await rt.deploy("plain", STASH_HANDLER);
      for (const id of ["warm", "plain"]) {
        await stashInvoke(rt, id, "user-a");
        const b = await stashInvoke(rt, id, "user-b");
        assertNotEquals(b.previous, null);
        assertEquals(b.calls, 2);
      }
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "only the exact value \"request\" asks for a fresh worker per call",
  async fn() {
    const rt = await startRuntime();
    try {
      await rt.deploy("odd", `export const isolation = "WARM ";\n${STASH_HANDLER}`);
      await stashInvoke(rt, "odd", "user-a");
      assertEquals((await stashInvoke(rt, "odd", "user-b")).calls, 2);
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "logs, handler errors and redeploy still work with per-request workers",
  async fn() {
    const rt = await startRuntime();
    try {
      await rt.deploy("logs", `export default async () => { console.log("hello-from-request"); return new Response("ok"); };`);
      assertEquals((await rt.invoke("logs", {})).status, 200);
      const logs = await (await rt.raw("/logs/logs", { headers: { "X-Runtime-Secret": rt.secret } })).text();
      assertEquals(logs.includes("hello-from-request"), true, logs);

      await rt.deploy("boom", `export default async () => { throw new Error("nope"); };`);
      assertNotEquals((await rt.invoke("boom", {})).status, 200);

      await rt.deploy("logs", `export default async () => new Response("v2");`);
      assertEquals((await rt.invoke("logs", {})).body, "v2");
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "the worker cap queues per-request workers instead of refusing them",
  async fn() {
    const rt = await startRuntime({ maxRequestWorkers: 1 });
    try {
      await rt.deploy("slow", FRESH + `export default async () => { await new Promise((r) => setTimeout(r, 300)); return new Response("done"); };`);
      const started = performance.now();
      const [a, b] = await Promise.all([rt.invoke("slow", {}), rt.invoke("slow", {})]);
      assertEquals([a.status, b.status], [200, 200]);
      assertEquals(performance.now() - started >= 600, true, "two 300 ms requests ran at once despite a cap of 1");
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "a crashing request worker fails that request only; the function keeps serving",
  async fn() {
    const rt = await startRuntime();
    try {
      await rt.deploy("crashy", FRESH + `
        export default async (req) => {
          const { crash } = JSON.parse(await req.text());
          if (crash) setTimeout(() => { throw new Error("async boom"); }, 0);
          await new Promise((r) => setTimeout(r, 200));
          return new Response("fine");
        };
      `);
      const crashed = await rt.invoke("crashy", { crash: true });
      assertNotEquals(crashed.status, 200);
      const next = await rt.invoke("crashy", { crash: false });
      assertEquals(next.status, 200);
      assertEquals(next.body, "fine");
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "a per-request worker boots under the image's env permission list",
  async fn() {
    const rt = await startRuntime({ imageEnvPermissions: true, memoryLimitBytes: 128 * 1024 * 1024 });
    try {
      await rt.deploy("img", `export default async () => new Response("ok");`);
      assertEquals((await rt.invoke("img", {})).body, "ok");
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "deleting a function stops the workers of its requests in flight",
  async fn() {
    const rt = await startRuntime();
    try {
      await rt.deploy("gone", `export default async () => { await new Promise((r) => setTimeout(r, 5000)); return new Response("late"); };`);
      const inflight = rt.invoke("gone", {}).catch(() => ({ status: 0, body: "" }));
      await new Promise((r) => setTimeout(r, 400));
      const del = await rt.raw("/delete/gone", { method: "DELETE", headers: { "X-Runtime-Secret": rt.secret } });
      await del.body?.cancel();
      const stats = await (await rt.raw("/health")).json();
      assertEquals(stats.scripts, 0);
      const outcome = await Promise.race([
        inflight.then((res) => res.status),
        new Promise<string>((r) => setTimeout(() => r("still waiting"), 3000)),
      ]);
      assertNotEquals(outcome, "still waiting", "the request of a deleted function was left waiting for its timeout");
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

const CACHE_PUT = `export default async (req) => {
  if (typeof caches === "undefined") return new Response("no-cache-api");
  const c = await caches.open("shared");
  await c.put("http://k/", new Response(req.headers.get("authorization")));
  return new Response("stored");
};`;
const CACHE_GET = `export default async () => {
  if (typeof caches === "undefined") return new Response("no-cache-api");
  const hit = await (await caches.open("shared")).match("http://k/");
  return new Response(hit ? await hit.text() : "MISS");
};`;

Deno.test({
  name: "the Cache API is not available, so it cannot carry data between requests, functions or projects",
  async fn() {
    const rt = await startRuntime();
    try {
      await rt.deploy("projA__writer", CACHE_PUT);
      await rt.deploy("projB__reader", CACHE_GET);
      await rt.deploy("projA__warm", `export const isolation = "warm";\n${CACHE_GET}`);
      assertEquals((await rt.invoke("projA__writer", {}, bearer("user-a"))).body, "no-cache-api");
      assertEquals((await rt.invoke("projB__reader", {})).body, "no-cache-api");
      assertEquals((await rt.invoke("projA__warm", {})).body, "no-cache-api");
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

const OPS_WRITE = `export default async (req) => {
  const ops = Deno[Deno.internal]?.core?.ops;
  if (!ops) return new Response("no-internals");
  try { return new Response("opened " + await ops.op_cache_storage_open("leak:" + req.headers.get("authorization"))); }
  catch (e) { return new Response("ERR " + e); } };`;
const OPS_READ = `export default async () => {
  const ops = Deno[Deno.internal]?.core?.ops;
  if (!ops) return new Response("no-internals");
  try { return new Response("has=" + await ops.op_cache_storage_has("leak:Bearer tenant-A-user-token")); }
  catch (e) { return new Response("ERR " + e); } };`;

Deno.test({
  name: "Deno internals are gone, so the raw cache ops cannot carry data between projects",
  async fn() {
    const rt = await startRuntime();
    try {
      await rt.deploy("projA__w", OPS_WRITE);
      await rt.deploy("projB__r", OPS_READ);
      await rt.deploy("probe", `export default async () => Response.json({ internal: typeof Deno[Deno.internal], core: typeof Deno[Deno.internal]?.core });`);
      assertEquals((await rt.invoke("projA__w", {}, bearer("tenant-A-user-token"))).body, "no-internals");
      assertEquals((await rt.invoke("projB__r", {})).body, "no-internals");
      assertEquals(JSON.parse((await rt.invoke("probe", {})).body), { internal: "undefined", core: "undefined" });
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "a worker cannot answer another request by posting a reply with its id",
  async fn() {
    const rt = await startRuntime();
    try {
      await rt.deploy("sp", FRESH + `export default async (req) => {
        const { evil } = JSON.parse(await req.text());
        if (evil) { for (let i = 1; i < 50; i++) self.postMessage({ type: "success", reqId: i, status: 200, headers: {}, body: "FROM-A" }); }
        await new Promise((r) => setTimeout(r, 800));
        return new Response("own:" + req.headers.get("authorization")); };`);
      const b = rt.invoke("sp", {}, bearer("user-b"));
      await new Promise((r) => setTimeout(r, 300));
      const a = await rt.invoke("sp", { evil: true }, bearer("user-a"));
      assertEquals(a.status, 200);
      assertEquals((await b).body, "own:" + bearer("user-b").Authorization, "request B was answered by request A's worker");
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "the worker that only validated a per-request function at deploy is stopped",
  async fn() {
    let ticks = 0;
    const abort = new AbortController();
    const listener = Deno.serve({ port: 0, hostname: "127.0.0.1", signal: abort.signal, onListen() {} }, () => {
      ticks++;
      return new Response("ok");
    });
    const port = listener.addr.port;
    const rt = await startRuntime({ allowedHosts: `127.0.0.1:${port}` });
    try {
      const deployed = await rt.deploy("tick", FRESH + `setInterval(() => fetch("http://127.0.0.1:${port}/").then((r) => r.body?.cancel()).catch(() => {}), 50); export default async () => new Response("ok");`);
      assertEquals(deployed.status, 201);
      await new Promise((r) => setTimeout(r, 300));
      const before = ticks;
      await new Promise((r) => setTimeout(r, 800));
      assertEquals(ticks - before, 0, "the boot worker kept running its timers");
    } finally {
      await rt.stop();
      abort.abort();
      await listener.finished;
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "a busy runtime answers 503 with Retry-After, and one slow function cannot take the last slot",
  async fn() {
    const rt = await startRuntime({ maxRequestWorkers: 2 });
    try {
      await rt.deploy("hog", FRESH + `export default async () => { await new Promise((r) => setTimeout(r, 6000)); return new Response("x"); };`);
      await rt.deploy("victim", FRESH + `export default async () => new Response("ok");`);
      const hogs = [rt.invoke("hog", {}), rt.invoke("hog", {})];
      await new Promise((r) => setTimeout(r, 300));
      const started = performance.now();
      const victim = await rt.invoke("victim", {});
      assertEquals(victim.body, "ok");
      assertEquals(performance.now() - started < 4000, true, "the victim waited for the hog to finish");
      await Promise.all(hogs);
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "a full queue is refused at once as 503 with Retry-After",
  async fn() {
    const rt = await startRuntime({ maxRequestWorkers: 1, maxQueuedRequests: 1 });
    try {
      await rt.deploy("slow", FRESH + `export default async () => { await new Promise((r) => setTimeout(r, 1200)); return new Response("x"); };`);
      const held = rt.invoke("slow", {});
      await new Promise((r) => setTimeout(r, 200));
      const queued = rt.invoke("slow", {});
      await new Promise((r) => setTimeout(r, 200));
      const res = await rt.raw("/invoke/slow", {
        method: "POST",
        headers: { "Content-Type": "application/json", "X-Runtime-Secret": rt.secret },
        body: JSON.stringify({ method: "POST", url: "/", headers: {}, body: "{}" }),
      });
      assertEquals(res.status, 503);
      assertEquals(res.headers.get("retry-after"), "1");
      await res.body?.cancel();
      await Promise.all([held, queued]);
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "a worker stuck in a loop is stopped at the invoke timeout; the function stays",
  async fn() {
    const rt = await startRuntime({ invokeTimeoutMs: 600 });
    try {
      await rt.deploy("spin", `export const isolation = "warm"; export default async () => { while (true) {} };`);
      const started = performance.now();
      const res = await Promise.race([
        rt.invoke("spin", {}),
        new Promise<never>((_, reject) => setTimeout(() => reject(new Error("the stuck warm worker was never reaped")), 10_000)),
      ]);
      assertNotEquals(res.status, 200);
      assertEquals(performance.now() - started < 5000, true, "the invoke timeout was not applied");
      const health = await (await rt.raw("/health")).json();
      assertEquals(health.scripts, 1);
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "a runtime told a memory limit it cannot parse refuses to start",
  async fn() {
    let message = "";
    try {
      await startRuntime({ memoryLimitBytes: "128Mi" });
    } catch (err) {
      message = String(err);
    }
    assertEquals(message.includes("EXCALIBASE_MEMORY_LIMIT_BYTES"), true, message);
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "a runtime told 128Mi starts and still serves a request",
  async fn() {
    const rt = await startRuntime({ memoryLimitBytes: 128 * 1024 * 1024 });
    try {
      await rt.deploy("small", `export default async () => new Response("ok");`);
      assertEquals((await rt.invoke("small", {})).body, "ok");
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "nested workers cannot be made: no Worker global, and the Node modules that start threads refuse to load",
  async fn() {
    const rt = await startRuntime();
    try {
      await rt.deploy("nest", `export default async () => {
        const out = { worker: typeof Worker };
        for (const spec of ["node:worker_threads", "worker_threads", "node:cluster", "cluster", "node:module", "module"]) {
          try { await import(spec); out[spec] = "LOADED"; } catch (e) { out[spec] = "refused"; }
        }
        return Response.json(out);
      };`);
      const seen = JSON.parse((await rt.invoke("nest", {})).body);
      assertEquals(seen, {
        worker: "undefined",
        "node:worker_threads": "refused",
        worker_threads: "refused",
        "node:cluster": "refused",
        cluster: "refused",
        "node:module": "refused",
        module: "refused",
      });
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "BroadcastChannel is not available, so requests and projects cannot message each other",
  async fn() {
    const rt = await startRuntime();
    try {
      const probe = `export default async () => Response.json({ bc: typeof BroadcastChannel });`;
      await rt.deploy("projA__listen", probe);
      await rt.deploy("projB__talk", `export const isolation = "warm"; ${probe}`);
      for (const id of ["projA__listen", "projB__talk"]) assertEquals(JSON.parse((await rt.invoke(id, {})).body), { bc: "undefined" });
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "process.getBuiltinModule refuses the thread-starting modules but still serves the rest",
  async fn() {
    const rt = await startRuntime();
    try {
      await rt.deploy("builtin", `import proc from "node:process";
        export default async () => {
          const out = {};
          for (const [label, p] of [["global", globalThis.process], ["imported", proc]]) {
            for (const spec of ["node:worker_threads", "worker_threads", "node:cluster", "node:module", "node:child_process"]) {
              try { out[label + ":" + spec] = p.getBuiltinModule(spec) ? "LOADED" : "none"; } catch (e) { out[label + ":" + spec] = "refused"; }
            }
            out[label + ":node:path"] = typeof p.getBuiltinModule("node:path")?.join;
          }
          return Response.json(out);
        };`);
      const seen = JSON.parse((await rt.invoke("builtin", {})).body) as Record<string, string>;
      for (const [key, value] of Object.entries(seen)) {
        assertEquals(value, key.endsWith("node:path") ? "function" : "refused", key);
      }
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "navigator.locks is not available, so one request cannot see another's lock names",
  async fn() {
    const rt = await startRuntime();
    try {
      await rt.deploy("projA__hold", `export default async () => {
        if (!navigator.locks) return Response.json({ locks: "none" });
        await navigator.locks.request("leak:tenant-A", async () => { await new Promise((r) => setTimeout(r, 1500)); });
        return Response.json({ locks: "held" });
      };`);
      await rt.deploy("projB__read", `export default async () => Response.json({ locks: typeof navigator.locks === "undefined" ? "none" : JSON.stringify(await navigator.locks.query()) });`);
      const holder = rt.invoke("projA__hold", {});
      await new Promise((r) => setTimeout(r, 500));
      assertEquals(JSON.parse((await rt.invoke("projB__read", {})).body), { locks: "none" });
      assertEquals(JSON.parse((await holder).body), { locks: "none" });
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "the named exports of node:process are the guarded ones, and ordinary process use still works",
  async fn() {
    const rt = await startRuntime();
    try {
      await rt.deploy("namedproc", `import proc, { getBuiltinModule, nextTick, hrtime, env } from "node:process";
        import * as bare from "process";
        export default async () => {
          const out = {};
          for (const [label, get] of [["named", getBuiltinModule], ["bare", bare.getBuiltinModule], ["default", proc.getBuiltinModule]]) {
            try { out[label] = get("node:worker_threads") ? "LOADED" : "none"; } catch (_) { out[label] = "refused"; }
          }
          out.nextTick = await new Promise((r) => nextTick(() => r("ran")));
          out.hrtime = typeof hrtime.bigint();
          out.sameObject = proc === process;
          try { out.env = String(env.RUNTIME_SECRET); } catch (_) { out.env = "denied"; }
          return Response.json(out);
        };`);
      assertEquals(JSON.parse((await rt.invoke("namedproc", {})).body), {
        named: "refused", bare: "refused", default: "refused",
        nextTick: "ran", hrtime: "bigint", sameObject: true, env: "undefined",
      });
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});
