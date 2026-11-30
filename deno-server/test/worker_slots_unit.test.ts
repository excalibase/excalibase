import { assertEquals, assertRejects } from "https://deno.land/std@0.224.0/assert/mod.ts";
import { BusyError, busyResponse, WorkerSlots } from "../runtime/worker_slots.ts";

Deno.test("acquire hands out at most `limit` slots at once", async () => {
  const slots = new WorkerSlots(2);
  await slots.acquire(50);
  await slots.acquire(50);
  assertEquals(slots.inUse, 2);
  await assertRejects(() => slots.acquire(20), Error, "busy");
});

Deno.test("a released slot goes to the oldest waiter", async () => {
  const slots = new WorkerSlots(1);
  await slots.acquire(50);
  const order: string[] = [];
  const first = slots.acquire(1000).then(() => order.push("first"));
  const second = slots.acquire(1000).then(() => order.push("second"));
  slots.release();
  await first;
  assertEquals(order, ["first"]);
  slots.release();
  await second;
  assertEquals(order, ["first", "second"]);
  assertEquals(slots.inUse, 1);
});

Deno.test("a timed-out waiter leaves the queue and takes no slot", async () => {
  const slots = new WorkerSlots(1);
  await slots.acquire(50);
  await assertRejects(() => slots.acquire(10), Error, "busy");
  slots.release();
  assertEquals(slots.inUse, 0);
  await slots.acquire(10);
  assertEquals(slots.inUse, 1);
});

Deno.test("release without a held slot does not go negative", () => {
  const slots = new WorkerSlots(1);
  slots.release();
  assertEquals(slots.inUse, 0);
});

Deno.test("a queue bounded at one waiter refuses the next at once", async () => {
  const slots = new WorkerSlots(1, 1);
  await slots.acquire(50);
  const waiting = slots.acquire(1000);
  await assertRejects(() => slots.acquire(1000), BusyError);
  slots.release();
  await waiting;
});

Deno.test("idle means no slot held and nobody waiting", async () => {
  const slots = new WorkerSlots(1);
  assertEquals(slots.idle, true);
  await slots.acquire(50);
  assertEquals(slots.idle, false);
  slots.release();
  assertEquals(slots.idle, true);
});

Deno.test("busyResponse maps BusyError to 503 with Retry-After and nothing else", async () => {
  const res = busyResponse(new BusyError("runtime busy"), { "Content-Type": "application/json" });
  assertEquals(res?.status, 503);
  assertEquals(res?.headers.get("retry-after"), "1");
  assertEquals(await res?.json(), { error: "runtime busy" });
  assertEquals(busyResponse(new Error("other"), {}), null);
});
