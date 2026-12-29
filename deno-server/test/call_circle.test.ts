// EXC-1318: functions call each other through the platform's public address. A circle of such calls ends when there
// is no worker or turn left, and the answer has to say that a circle looks like this, not only that it is busy.

import { assert, assertEquals, assertStringIncludes } from "https://deno.land/std@0.224.0/assert/mod.ts";
import { type RuntimeHandle, startRuntime } from "./harness.ts";

const NO_SANITIZE = { sanitizeOps: false, sanitizeResources: false };

// A call to `/<name>` of this server is a call of the function p__<name>, as /functions/v1 is on the platform.
function publicAddress(runtime: () => RuntimeHandle) {
  const server = Deno.serve({ port: 0, hostname: "127.0.0.1", onListen: () => {} }, async (req) => {
    const rt = runtime();
    const res = await rt.raw(`/invoke/p__${new URL(req.url).pathname.slice(1)}`, {
      method: "POST",
      headers: { "X-Runtime-Secret": rt.secret },
      body: JSON.stringify({ method: "POST", url: "/", headers: {}, body: "" }),
    });
    // The function's answer travels inside a 200; a refusal is passed on whole, so its code can be read.
    if (!res.ok) return res;
    const answer = await res.json() as { status: number; body: string };
    return new Response(answer.body, { status: answer.status });
  });
  return { host: `127.0.0.1:${server.addr.port}`, close: () => server.shutdown() };
}

const calls = (host: string, next: string) =>
  `export default async () => { const r = await fetch("http://${host}/${next}"); return new Response(await r.text(), { status: r.status }); };`;

async function circle(env: Record<string, string>, ring: string[]): Promise<{ status: number; body: string }> {
  let rt: RuntimeHandle;
  const address = publicAddress(() => rt);
  rt = await startRuntime({ allowedHosts: address.host, env });
  try {
    for (const [i, name] of ring.entries()) {
      const deployed = await rt.deploy(`p__${name}`, calls(address.host, ring[(i + 1) % ring.length]));
      assertEquals(deployed.status, 201, await deployed.text());
    }
    const res = await rt.invoke(`p__${ring[0]}`, { method: "POST", url: "/", headers: {}, body: "" });
    const health = await rt.raw("/health");
    assert(health.ok, "the runtime is still up");
    await health.body?.cancel();
    return { status: res.status, body: res.body };
  } finally {
    await rt.stop();
    await address.close();
  }
}

for (const [name, env, ring] of [
  ["a function that calls itself", { EXCALIBASE_WORKER_MAX_IN_FLIGHT: "3" }, ["loop"]],
  ["two functions that call each other", { EXCALIBASE_WORKER_MAX_IN_FLIGHT: "3" }, ["a", "b"]],
  ["a circle longer than the runtime has places", { EXCALIBASE_MAX_REQUEST_WORKERS: "2" }, ["a", "b", "c"]],
] as const) {
  Deno.test({
    name: `${name} ends with an answer that names the circle`,
    async fn() {
      const answer = await circle(env, [...ring]);
      assertEquals(answer.status, 503, answer.body);
      assertStringIncludes(answer.body, "call each other in a circle");
      // Provisioning words this refusal itself and knows it by this code (server-go/internal/edgefn).
      assertStringIncludes(answer.body, '"code":"no_free_slot"');
    },
    ...NO_SANITIZE,
  });
}
