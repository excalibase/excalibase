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
  name: "a function deleted or redeployed after an eviction behaves as before",
  async fn() {
    const rt = await startRuntime({ warmIdleTtlMs: TTL_MS });
    try {
      await rt.deploy("gone", COUNTER);
      await calls(rt, "gone");
      await sleep(TTL_MS * 3);
      assertEquals((await rt.raw("/delete/gone", { method: "DELETE", headers: { "X-Runtime-Secret": rt.secret } })).status, 200);
      assertEquals((await rt.invoke("gone", {})).body.includes("function not found"), true);
      await rt.deploy("redo", COUNTER);
      await sleep(TTL_MS * 3);
      await rt.deploy("redo", COUNTER);
      assertEquals(await calls(rt, "redo"), 1);
    } finally {
      await rt.stop();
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
