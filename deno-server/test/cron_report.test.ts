// EXC-1258: a function's scheduled jobs are declared with the library, which the control plane's bundle does not
// carry. The runtime loads it, so the deploy answer says which jobs the loaded module declares.

import { assertEquals } from "https://deno.land/std@0.224.0/assert/mod.ts";
import { startRuntime } from "./harness.ts";

const HANDLER = `export default async () => new Response("ok");`;

// The harness's subprocess and fetches outlive a test's own bookkeeping, as in the other runtime tests.
const test = (name: string, fn: () => Promise<void>) => Deno.test({ name, fn, sanitizeOps: false, sanitizeResources: false });

async function deployed(code: string): Promise<Record<string, unknown>> {
  const rt = await startRuntime({ v2Enabled: true });
  try {
    const res = await rt.deploy("cron-fn", code);
    const body = await res.json();
    assertEquals(res.status, 201, JSON.stringify(body));
    return body;
  } finally {
    await rt.stop();
  }
}

test("cron report: jobs declared with the vendored library are in the deploy answer", async () => {
  const body = await deployed(`import { cronJobs } from "npm:@excalibase/server@0.13.0";
const crons = cronJobs();
crons.interval("tick", { minutes: 1 }, { moduleName: "cron-fn", exportName: "default" }, { job: "a" });
${HANDLER}`);
  assertEquals(body.cronJobs, [{
    name: "tick",
    schedule: { kind: "interval", hours: 0, minutes: 1, seconds: 0 },
    fnRef: { moduleName: "cron-fn", exportName: "default" },
    args: { job: "a" },
  }]);
});

test("cron report: a module that declares none reports an empty list", async () => {
  const body = await deployed(HANDLER);
  assertEquals(body.cronJobs, []);
  assertEquals(body.id, "cron-fn");
});

for (const [name, table] of [
  ["not a list", "5"],
  ["not representable", "[{ name: 1n }]"],
  ["more jobs than allowed", "Array.from({ length: 101 }, () => ({}))"],
  ["larger than allowed", "[{ name: 'x'.repeat(300 * 1024) }]"],
]) {
  test(`cron report: a table that is ${name} is reported unreadable`, async () => {
    const body = await deployed(`globalThis.__excalibase_crons = ${table};\n${HANDLER}`);
    assertEquals(body.cronJobs, null);
  });
}
