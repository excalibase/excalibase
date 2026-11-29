// EXC-336 — a function's module scope must not carry one end user's data
// into the next end user's request. Each invocation runs in a fresh worker
// unless the function opts into `export const isolation = "warm"`.

import { assertEquals, assertNotEquals } from "https://deno.land/std@0.224.0/assert/mod.ts";
import { makeUnsignedJwt, startRuntime } from "./harness.ts";

const NO_SANITIZE = { sanitizeOps: false, sanitizeResources: false };

function bearer(sub: string): Record<string, string> {
  return { Authorization: "Bearer " + makeUnsignedJwt({ sub, iss: "https://issuer.example" }) };
}

// Echoes what the module global held BEFORE this request, then stores this
// request's caller token in it: the shape of an auth-token or user-id leak.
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
      assertEquals((await rt.deploy("stash", STASH_HANDLER)).status, 201);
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
      await rt.deploy("stash", STASH_HANDLER);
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
      await rt.deploy("slow", `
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
      await rt.deploy("v2stash", `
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
  name: "isolation = \"warm\" is an explicit opt-in that keeps module state between requests",
  async fn() {
    const rt = await startRuntime();
    try {
      await rt.deploy("warm", `export const isolation = "warm";\n${STASH_HANDLER}`);
      await stashInvoke(rt, "warm", "user-a");
      const b = await stashInvoke(rt, "warm", "user-b");
      assertNotEquals(b.previous, null);
      assertEquals(b.calls, 2);
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "any other isolation value falls back to a fresh worker per request",
  async fn() {
    const rt = await startRuntime();
    try {
      await rt.deploy("odd", `export const isolation = "WARM ";\n${STASH_HANDLER}`);
      await stashInvoke(rt, "odd", "user-a");
      assertEquals((await stashInvoke(rt, "odd", "user-b")).previous, null);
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
      await rt.deploy("slow", `export default async () => { await new Promise((r) => setTimeout(r, 300)); return new Response("done"); };`);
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
      await rt.deploy("crashy", `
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
    const rt = await startRuntime({ imageEnvPermissions: true });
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
