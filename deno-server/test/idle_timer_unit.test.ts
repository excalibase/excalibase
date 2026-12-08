import { assertEquals, assertThrows } from "https://deno.land/std@0.224.0/assert/mod.ts";
import { FakeTime } from "https://deno.land/std@0.224.0/testing/time.ts";
import { createIdleTimer, DEFAULT_WARM_IDLE_TTL_MS, warmIdleTtlMs } from "../runtime/idle_timer.ts";

const TTL = 1000;
const env = (value?: string) => ({ get: () => value });

Deno.test("an idle worker is evicted once the TTL passes", () => {
  using time = new FakeTime();
  let evicted = 0;
  const timer = createIdleTimer(TTL, () => false, () => evicted++);
  timer.start();
  time.tick(TTL - 1);
  assertEquals(evicted, 0);
  time.tick(1);
  assertEquals(evicted, 1);
});

Deno.test("activity pushes the eviction out by a full TTL", () => {
  using time = new FakeTime();
  let evicted = 0;
  const timer = createIdleTimer(TTL, () => false, () => evicted++);
  timer.start();
  time.tick(900);
  timer.touch();
  time.tick(900);
  assertEquals(evicted, 0);
  time.tick(100);
  assertEquals(evicted, 1);
});

Deno.test("a busy worker is never evicted, and is checked again later", () => {
  using time = new FakeTime();
  let busy = true;
  let evicted = 0;
  const timer = createIdleTimer(TTL, () => busy, () => evicted++);
  timer.start();
  time.tick(TTL * 5);
  assertEquals(evicted, 0);
  busy = false;
  time.tick(TTL);
  assertEquals(evicted, 1);
});

Deno.test("cancel leaves no timer behind and start after eviction works again", () => {
  using time = new FakeTime();
  let evicted = 0;
  const timer = createIdleTimer(TTL, () => false, () => evicted++);
  timer.start();
  timer.cancel();
  time.tick(TTL * 3);
  assertEquals(evicted, 0);
  timer.start();
  time.tick(TTL);
  timer.start();
  time.tick(TTL);
  assertEquals(evicted, 2);
});

Deno.test("the timer does not keep the process alive", async () => {
  const code = `import { createIdleTimer } from "${new URL("../runtime/idle_timer.ts", import.meta.url).href}";
    createIdleTimer(3600000, () => false, () => {}).start();`;
  const run = new Deno.Command(Deno.execPath(), { args: ["eval", code], stdout: "null", stderr: "null" }).spawn();
  const timeout = setTimeout(() => run.kill("SIGKILL"), 15_000);
  const status = await run.status;
  clearTimeout(timeout);
  assertEquals(status.success, true);
});

Deno.test("the TTL defaults to ten minutes and a bad value is refused by name", () => {
  assertEquals(DEFAULT_WARM_IDLE_TTL_MS, 600_000);
  assertEquals(warmIdleTtlMs(env()), DEFAULT_WARM_IDLE_TTL_MS);
  assertEquals(warmIdleTtlMs(env("30000")), 30_000);
  for (const bad of ["0", "-5", "soon", "NaN"]) {
    assertThrows(() => warmIdleTtlMs(env(bad)), Error, "EXCALIBASE_WARM_IDLE_TTL_MS");
  }
});
