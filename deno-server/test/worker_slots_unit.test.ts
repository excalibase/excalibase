import { assertEquals, assertRejects } from "https://deno.land/std@0.224.0/assert/mod.ts";
import { WorkerSlots } from "../runtime/worker_slots.ts";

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
