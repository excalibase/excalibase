// EXC-336: a worker's RPCs (ctx.runQuery, ctx.scheduler, ctx.storage) are
// answered on the worker that asked, so a request running on a worker of its
// own gets its own reply.

/** The reply a worker's RPC gets: the data, or a failure the worker rethrows. */
export type RpcResult = { ok: true; data: unknown } | { ok: false; error: string };

/** The failure reply for a thrown value; `fallback` names the RPC when nothing was thrown. */
export function rpcFailure(err: unknown, fallback: string): { ok: false; error: string } {
  let error = fallback;
  if (err instanceof Error) error = err.message;
  else if (typeof err === "string") error = err;
  return { ok: false, error };
}

/**
 * Run an RPC and post its outcome to `worker` as `replyType`. A worker that has
 * gone away by then (its request ended) cannot be answered; that is logged,
 * not thrown.
 */
export async function serveRpc(
  worker: Worker,
  replyType: string,
  rpcId: number,
  run: () => Promise<unknown>,
  toFailure: (err: unknown) => unknown,
): Promise<void> {
  let result: unknown;
  try {
    result = { ok: true, data: await run() };
  } catch (err) {
    result = toFailure(err);
  }
  try {
    worker.postMessage({ type: replyType, rpcId, result });
  } catch (postErr) {
    console.debug(`[runtime] ${replyType} postMessage failed:`, postErr);
  }
}
