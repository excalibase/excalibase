// EXC-336: the Cache API is closed at the filesystem, not by deleting a global.
import { assertEquals } from "https://deno.land/std@0.224.0/assert/mod.ts";
import { cacheClosedEnv } from "./harness.ts";

Deno.test({
  name: "a nested worker's caches.open().put() fails under the runtime's cache environment",
  async fn() {
    const probe = new URL("./image/cache-closed.ts", import.meta.url).pathname;
    const out = await new Deno.Command(Deno.execPath(), {
      args: ["run", "--allow-all", "--unstable-worker-options", probe],
      env: cacheClosedEnv(),
      stdout: "piped",
      stderr: "piped",
    }).output();
    assertEquals(new TextDecoder().decode(out.stdout).trim(), "CACHE-CLOSED");
    assertEquals(out.code, 0);
  },
  sanitizeOps: false,
  sanitizeResources: false,
});
