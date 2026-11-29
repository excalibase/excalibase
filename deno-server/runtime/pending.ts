// EXC-336: requests waiting on a worker's reply.

export interface FailablePending {
  timeout: number;
  worker: Worker;
  reject: (error: Error) => void;
}

/**
 * Fail the requests waiting on `worker` (or on every worker when none is
 * named) and forget them, so nothing waits for a reply that cannot come.
 */
export function failPending(pending: Map<number, FailablePending>, error: Error, worker?: Worker): void {
  for (const [reqId, request] of pending) {
    if (worker && request.worker !== worker) continue;
    clearTimeout(request.timeout);
    request.reject(error);
    pending.delete(reqId);
  }
}
