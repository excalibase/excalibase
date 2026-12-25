// The nesting depth a call starts at is a whole number of 0 or more.

import { assertEquals } from "https://deno.land/std@0.224.0/assert/mod.ts";
import { startRuntime } from "./harness.ts";

// Calls itself until it is refused, and says how many calls deep it got.
const SELF_CALL = `globalThis.__excalibase_default = {
  kind: "action",
  args: { parse: (a) => a },
  handler: async (ctx, args) => {
    if (args.n > 40) return { reached: args.n };
    try {
      return await ctx.runAction({ moduleName: "self", exportName: "default" }, { n: args.n + 1 });
    } catch (_) {
      return { reached: args.n };
    }
  },
};`;

async function reached(body: unknown): Promise<number> {
  const rt = await startRuntime({ v2Enabled: true });
  try {
    await rt.deploy("p__self", SELF_CALL);
    const res = await rt.invoke("p__self", body);
    return JSON.parse(res.body).data.reached;
  } finally {
    await rt.stop();
  }
}

for (const runDepth of [-30, 2.5, "3"]) {
  Deno.test({
    name: `a starting depth of ${JSON.stringify(runDepth)} counts as 0`,
    async fn() {
      assertEquals(await reached({ args: { n: 0 }, runDepth }), await reached({ args: { n: 0 } }));
    },
    sanitizeOps: false,
    sanitizeResources: false,
  });
}
