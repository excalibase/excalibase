import { assertEquals } from "https://deno.land/std@0.224.0/assert/mod.ts";
import { startRuntime } from "./harness.ts";

// The example Studio offers for a schedule, as the real runtime takes it.
const EXAMPLE = new URL("../../frontend/src/components/functions/v2/scheduleExample.txt", import.meta.url);

Deno.test({
  name: "the schedule example reports its job and runs as the scheduler calls it",
  sanitizeOps: false,
  sanitizeResources: false,
  fn: async () => {
    // The runtime takes what a deploy's bundler makes: the library by its pinned name and no types. Both are done by
    // hand here; a type added to the example makes this deploy fail.
    const code = (await Deno.readTextFile(EXAMPLE))
      .replaceAll("__FUNCTION_ID__", "nightly")
      .replace("(req: Request): Promise<Response>", "(req)")
      .replace('"@excalibase/server"', '"npm:@excalibase/server@0.13.0"');
    const rt = await startRuntime({ v2Enabled: true });
    try {
      const res = await rt.deploy("proj_p1__nightly", code);
      const body = await res.json();
      assertEquals(res.status, 201, JSON.stringify(body));
      assertEquals(body.cronJobs.length, 1);
      assertEquals(body.cronJobs[0].fnRef, { moduleName: "nightly", exportName: "default" });
      for (const call of [{ args: { from: "schedule" } }, ""]) {
        const ran = await rt.invoke("proj_p1__nightly", call);
        assertEquals(ran.status, 200, ran.body);
      }
    } finally {
      await rt.stop();
    }
  },
});
