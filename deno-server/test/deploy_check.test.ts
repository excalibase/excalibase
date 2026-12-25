// EXC-31: a deploy takes traffic only after its module has loaded in the real runtime. The check starts the
// function's worker with the sandbox, limits and egress of a normal start, runs its top-level code, waits for the
// worker to register its handler, and never calls the handler. A version that does not pass is refused with the
// reason, and the version that was running keeps answering.

import { assertEquals, assertStringIncludes } from "https://deno.land/std@0.224.0/assert/mod.ts";
import { startRuntime } from "./harness.ts";

const opts = { sanitizeOps: false, sanitizeResources: false };

type Rt = Awaited<ReturnType<typeof startRuntime>>;

async function logText(rt: Rt, id: string): Promise<string> {
  const res = await rt.raw(`/logs/${id}`, { headers: { "X-Runtime-Secret": rt.secret } });
  if (res.status !== 200) return "";
  const body = await res.json() as { logs: { level: string; msg: string }[] };
  return body.logs.map((l) => `${l.level}: ${l.msg}`).join("\n");
}

async function refusedAndKept(rt: Rt, broken: string): Promise<string> {
  assertEquals((await rt.deploy("keep", `export default () => new Response("v1");`)).status, 201);
  const res = await rt.deploy("keep", broken);
  assertEquals(res.status, 400, await res.clone().text());
  const reason = (await res.json() as { error: string }).error;
  const served = await rt.invoke("keep", {});
  assertEquals([served.status, served.body], [200, "v1"]);
  return reason;
}

Deno.test({
  name: "a module that does not parse is refused with the reason and the old version keeps serving",
  async fn() {
    const rt = await startRuntime({ v2Enabled: true });
    try {
      const reason = await refusedAndKept(rt, `export default () => { `);
      assertEquals(reason.length > 0, true);
    } finally {
      await rt.stop();
    }
  },
  ...opts,
});

Deno.test({
  name: "a module that throws while it loads is refused with its message and the old version keeps serving",
  async fn() {
    const rt = await startRuntime({ v2Enabled: true });
    try {
      const reason = await refusedAndKept(rt, `throw new Error("STRIPE_KEY is not set"); export default () => new Response("v2");`);
      assertStringIncludes(reason, "STRIPE_KEY is not set");
      assertStringIncludes(await logText(rt, "keep"), "STRIPE_KEY is not set");
    } finally {
      await rt.stop();
    }
  },
  ...opts,
});

Deno.test({
  name: "a module that does not finish loading at deploy is refused, and the reason states what was seen, not a cause",
  async fn() {
    const rt = await startRuntime({ v2Enabled: true });
    try {
      const reason = await refusedAndKept(rt, `await new Promise(() => {}); export default () => new Response("v2");`);
      assertStringIncludes(reason, "did not finish loading");
      assertStringIncludes(reason, "seconds");
      assertEquals(reason.includes("still running"), false);
    } finally {
      await rt.stop();
    }
  },
  ...opts,
});

Deno.test({
  name: "a first deploy that is refused leaves nothing half-live",
  async fn() {
    const rt = await startRuntime({ v2Enabled: true });
    try {
      assertEquals((await rt.deploy("fresh", `throw new Error("boom at import");`)).status, 400);
      const scripts = await (await rt.raw("/scripts", { headers: { "X-Runtime-Secret": rt.secret } })).json() as { scripts: { id: string }[] };
      assertEquals(scripts.scripts.some((s) => s.id === "fresh"), false);
      assertEquals((await rt.invoke("fresh", {})).status === 200, false);
    } finally {
      await rt.stop();
    }
  },
  ...opts,
});

Deno.test({
  name: "the check runs the module's top level and never calls its handler",
  async fn() {
    const rt = await startRuntime({ v2Enabled: true });
    try {
      const code = `console.log("TOP LEVEL RAN");
export default () => { console.log("HANDLER RAN"); return new Response("ok"); };`;
      assertEquals((await rt.deploy("probe", code)).status, 201);
      const afterDeploy = await logText(rt, "probe");
      assertEquals(afterDeploy.includes("HANDLER RAN"), false, afterDeploy);
      assertEquals((await rt.invoke("probe", {})).status, 200);
      assertStringIncludes(await logText(rt, "probe"), "HANDLER RAN");
    } finally {
      await rt.stop();
    }
  },
  ...opts,
});

Deno.test({
  name: "a worker that does not finish loading for a request is not the function's refusal: the invoke answers as it always did",
  async fn() {
    const rt = await startRuntime({ v2Enabled: true });
    try {
      // Loads at once at deploy; a request that comes after `hangAfter` finds the same module stuck at its top level
      // (a slow host, a registry that stopped answering), which is not something the caller's code was refused for.
      const hangAfter = Date.now() + 1500;
      // It asks for a worker per call, so a request loads the module again.
      const code = `export const isolation = "request";
if (Date.now() > ${hangAfter}) await new Promise(() => {});
export default () => new Response("ok");`;
      assertEquals((await rt.deploy("slow-start", code)).status, 201);
      await new Promise((resolve) => setTimeout(resolve, 2000));
      const res = await rt.invoke("slow-start", {});
      assertEquals(res.status, 500, res.body);
      assertEquals(res.body.includes("worker init timeout"), true, res.body);
      assertEquals(res.body.includes("did not finish loading"), false, res.body);
    } finally {
      await rt.stop();
    }
  },
  ...opts,
});
