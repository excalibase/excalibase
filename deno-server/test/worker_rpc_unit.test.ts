import { assertEquals } from "https://deno.land/std@0.224.0/assert/mod.ts";
import { rpcFailure, serveRpc } from "../runtime/worker_rpc.ts";

function recorder(): { worker: Worker; posted: unknown[] } {
  const posted: unknown[] = [];
  return { worker: { postMessage: (m: unknown) => posted.push(m) } as unknown as Worker, posted };
}

Deno.test("serveRpc answers the asking worker with the data", async () => {
  const { worker, posted } = recorder();
  await serveRpc(worker, "storageResult", 7, () => Promise.resolve({ id: 1 }), (e) => rpcFailure(e, "storage error"));
  assertEquals(posted, [{ type: "storageResult", rpcId: 7, result: { ok: true, data: { id: 1 } } }]);
});

Deno.test("serveRpc answers a failure with the mapped failure", async () => {
  const { worker, posted } = recorder();
  await serveRpc(worker, "schedulerResult", 3, () => Promise.reject(new Error("refused")), (e) => rpcFailure(e, "scheduler error"));
  assertEquals(posted, [{ type: "schedulerResult", rpcId: 3, result: { ok: false, error: "refused" } }]);
});

Deno.test("serveRpc does not throw when the worker can no longer be answered", async () => {
  const gone = { postMessage: () => { throw new Error("worker terminated"); } } as unknown as Worker;
  await serveRpc(gone, "runXResult", 1, () => Promise.resolve(null), (e) => rpcFailure(e, "runX error"));
});

Deno.test("rpcFailure uses the message of an Error, the value itself, or the fallback", () => {
  assertEquals(rpcFailure(new Error("boom"), "x").error, "boom");
  assertEquals(rpcFailure("plain", "x").error, "plain");
  assertEquals(rpcFailure(undefined, "storage error").error, "storage error");
  assertEquals(rpcFailure({ code: 1 }, "scheduler error").error, "scheduler error");
});
