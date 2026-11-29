import { assertEquals } from "https://deno.land/std@0.224.0/assert/mod.ts";
import { logEntryFrom, projectIdOf, settleReply } from "../runtime/worker_messages.ts";

Deno.test("logEntryFrom keeps a well-formed line and defaults the rest", () => {
  assertEquals(logEntryFrom({ level: "warn", msg: "hi", ts: 5 }, 99), { level: "warn", msg: "hi", ts: 5 });
  assertEquals(logEntryFrom({ level: 1, msg: null }, 99), { level: "log", msg: "", ts: 99 });
});

Deno.test("projectIdOf splits `${project}__${fn}` and returns empty without a project", () => {
  assertEquals(projectIdOf("proj__fn"), "proj");
  assertEquals(projectIdOf("plain"), "");
  assertEquals(projectIdOf("__fn"), "");
});

function waiting() {
  const outcomes: unknown[] = [];
  const pending = new Map([[1, {
    timeout: 0,
    resolve: (r: unknown) => outcomes.push(["resolved", r]),
    reject: (e: Error) => outcomes.push(["rejected", e.message]),
  }]]);
  return { pending, outcomes, counters: { invocationsTotal: 0, invocationsError: 0 } };
}

Deno.test("settleReply resolves the waiting request with the worker's response", () => {
  const { pending, outcomes, counters } = waiting();
  settleReply(pending, { type: "success", reqId: 1, status: 201, headers: { a: "b" }, body: "x", failed: true }, counters);
  assertEquals(outcomes, [["resolved", { status: 201, headers: { a: "b" }, body: "x", failed: true }]]);
  assertEquals([pending.size, counters], [0, { invocationsTotal: 1, invocationsError: 0 }]);
});

Deno.test("settleReply defaults a bare success to 200 with no headers or body", () => {
  const { pending, outcomes, counters } = waiting();
  settleReply(pending, { type: "success", reqId: 1 }, counters);
  assertEquals(outcomes, [["resolved", { status: 200, headers: {}, body: "" }]]);
});

Deno.test("settleReply rejects with the worker's error, or a default", () => {
  const first = waiting();
  settleReply(first.pending, { type: "error", reqId: 1, error: "bad" }, first.counters);
  assertEquals(first.outcomes, [["rejected", "bad"]]);
  assertEquals(first.counters, { invocationsTotal: 1, invocationsError: 1 });
  const second = waiting();
  settleReply(second.pending, { type: "error", reqId: 1 }, second.counters);
  assertEquals(second.outcomes, [["rejected", "worker error"]]);
});

Deno.test("settleReply drops replies nobody waits for or that carry no request id", () => {
  const { pending, outcomes, counters } = waiting();
  settleReply(pending, { type: "success", reqId: 2 }, counters);
  settleReply(pending, { type: "success" }, counters);
  assertEquals(outcomes, []);
  assertEquals([pending.size, counters.invocationsTotal], [1, 0]);
});
