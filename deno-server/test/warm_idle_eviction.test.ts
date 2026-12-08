// EXC-339 — a warm function's worker is given up after sitting idle, never while busy.

import { assertEquals } from "https://deno.land/std@0.224.0/assert/mod.ts";
import { startRuntime } from "./harness.ts";

const NO_SANITIZE = { sanitizeOps: false, sanitizeResources: false };
const TTL_MS = 600;
const sleep = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms));

const COUNTER = `export const isolation = "warm";
let calls = 0;
export default async (req) => {
  const { wait } = await req.json();
  if (wait) await new Promise((r) => setTimeout(r, wait));
  calls++;
  return Response.json({ calls });
};`;

async function calls(rt: Awaited<ReturnType<typeof startRuntime>>, id: string, wait = 0) {
  const res = await rt.invoke(id, { wait });
  assertEquals(res.status, 200, res.body);
  return (JSON.parse(res.body) as { calls: number }).calls;
}

Deno.test({
  name: "an idle warm worker is evicted and the next request gets a fresh one, not an error",
  async fn() {
    const rt = await startRuntime({ warmIdleTtlMs: TTL_MS });
    try {
      await rt.deploy("idle", COUNTER);
      assertEquals(await calls(rt, "idle"), 1);
      assertEquals(await calls(rt, "idle"), 2);
      await sleep(TTL_MS * 3);
      assertEquals(await calls(rt, "idle"), 1);
      assertEquals(await calls(rt, "idle"), 2);
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "a worker with a request still running is not evicted",
  async fn() {
    const rt = await startRuntime({ warmIdleTtlMs: TTL_MS });
    try {
      await rt.deploy("busy", COUNTER);
      await calls(rt, "busy");
      const slow = calls(rt, "busy", TTL_MS * 3);
      await sleep(TTL_MS * 2);
      assertEquals(await slow, 2);
      assertEquals(await calls(rt, "busy"), 3);
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "requests arriving together after an eviction share one fresh worker",
  async fn() {
    const rt = await startRuntime({ warmIdleTtlMs: TTL_MS });
    try {
      await rt.deploy("burst", COUNTER);
      await calls(rt, "burst");
      await sleep(TTL_MS * 3);
      const seen = (await Promise.all([calls(rt, "burst"), calls(rt, "burst"), calls(rt, "burst")])).sort();
      assertEquals(seen, [1, 2, 3]);
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "a redeploy after an eviction runs the new code on a new worker, and the old one is not revived",
  async fn() {
    const rt = await startRuntime({ warmIdleTtlMs: TTL_MS });
    try {
      await rt.deploy("redo", COUNTER);
      await calls(rt, "redo");
      await sleep(TTL_MS * 3);
      await rt.deploy("redo", COUNTER.replace("calls++;", "calls += 100;"));
      assertEquals(await calls(rt, "redo"), 100);
      assertEquals(await calls(rt, "redo"), 200);
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "a deleted function stays deleted after its worker was evicted",
  async fn() {
    const rt = await startRuntime({ warmIdleTtlMs: TTL_MS });
    try {
      await rt.deploy("gone", COUNTER);
      await calls(rt, "gone");
      await sleep(TTL_MS * 3);
      assertEquals((await rt.raw("/delete/gone", { method: "DELETE", headers: { "X-Runtime-Secret": rt.secret } })).status, 200);
      assertEquals((await rt.invoke("gone", {})).body.includes("function not found"), true);
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

async function logsOf(rt: Awaited<ReturnType<typeof startRuntime>>, id: string): Promise<string> {
  return await (await rt.raw(`/logs/${id}`, { headers: { "X-Runtime-Secret": rt.secret } })).text();
}

Deno.test({
  name: "an eviction leaves a line in the function's logs saying what stopped and how to keep it",
  async fn() {
    const rt = await startRuntime({ warmIdleTtlMs: TTL_MS });
    try {
      await rt.deploy("noted", COUNTER);
      await calls(rt, "noted");
      await sleep(TTL_MS * 3);
      const logs = await logsOf(rt, "noted");
      assertEquals(logs.includes("warm worker stopped after"), true, logs);
      assertEquals(logs.includes("idleEviction = false"), true, logs);
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "idleEviction = false keeps a warm worker; any other value, or none, does not",
  async fn() {
    const rt = await startRuntime({ warmIdleTtlMs: TTL_MS });
    try {
      await rt.deploy("kept", `export const idleEviction = false;\n${COUNTER}`);
      await rt.deploy("text", `export const idleEviction = "false";\n${COUNTER}`);
      await calls(rt, "kept");
      await calls(rt, "text");
      await sleep(TTL_MS * 3);
      assertEquals(await calls(rt, "kept"), 2);
      assertEquals(await calls(rt, "text"), 1);
      assertEquals((await logsOf(rt, "kept")).includes("warm worker stopped"), false);
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "a TTL of 0 turns eviction off",
  async fn() {
    const rt = await startRuntime({ warmIdleTtlMs: 0 });
    try {
      await rt.deploy("off", COUNTER);
      await calls(rt, "off");
      await sleep(TTL_MS * 2);
      assertEquals(await calls(rt, "off"), 2);
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "a worker that keeps logging between requests is not idle",
  async fn() {
    const rt = await startRuntime({ warmIdleTtlMs: TTL_MS });
    try {
      await rt.deploy("chatty", `setInterval(() => console.log("tick"), 150);\n${COUNTER}`);
      await calls(rt, "chatty");
      await sleep(TTL_MS * 3);
      assertEquals(await calls(rt, "chatty"), 2);
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "a warm worker that fails to restart is logged, fails fast, recovers, and a redeploy clears the wait",
  async fn() {
    let healthy = true;
    let hits = 0;
    const upstream = Deno.serve({ port: 0, hostname: "127.0.0.1", onListen() {} }, () => {
      hits++;
      return healthy ? new Response("ok") : new Response("no", { status: 500 });
    });
    const port = (upstream.addr as Deno.NetAddr).port;
    const module = (marker: string) => `export const isolation = "warm";
const r = await fetch("http://127.0.0.1:${port}/");
if (!r.ok) throw new Error("upstream said no");
export default async () => Response.json({ calls: ${marker} });`;
    const rt = await startRuntime({ warmIdleTtlMs: TTL_MS, allowedHosts: "127.0.0.1" });
    try {
      assertEquals((await rt.deploy("flaky", module("1"))).status, 201);
      assertEquals(await calls(rt, "flaky"), 1);
      await sleep(TTL_MS * 3);
      healthy = false;
      hits = 0;
      assertEquals((await rt.invoke("flaky", {})).status >= 500, true);
      const logs = await logsOf(rt, "flaky");
      assertEquals(logs.includes("warm worker did not restart"), true, logs);
      assertEquals(logs.includes("upstream said no"), true, logs);
      for (let i = 0; i < 3; i++) assertEquals((await rt.invoke("flaky", {})).status >= 500, true);
      assertEquals(hits, 1, "requests inside the wait must not boot again");
      healthy = true;
      await sleep(3_200);
      assertEquals(await calls(rt, "flaky"), 1);

      await sleep(TTL_MS * 3);
      healthy = false;
      assertEquals((await rt.invoke("flaky", {})).status >= 500, true);
      healthy = true;
      assertEquals((await rt.deploy("flaky", module("7"))).status, 201);
      assertEquals(await calls(rt, "flaky"), 7);
    } finally {
      await rt.stop();
      await upstream.shutdown();
    }
  },
  ...NO_SANITIZE,
});

Deno.test({
  name: "a bad EXCALIBASE_WARM_IDLE_TTL_MS stops the runtime from starting",
  async fn() {
    let message = "";
    try {
      await (await startRuntime({ warmIdleTtlMs: "soon" })).stop();
    } catch (err) {
      message = String(err);
    }
    assertEquals(message.includes("EXCALIBASE_WARM_IDLE_TTL_MS"), true, message);
  },
  ...NO_SANITIZE,
});
