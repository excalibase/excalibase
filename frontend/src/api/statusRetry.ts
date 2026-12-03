// The first-run reads (vault status, setup status) gate the whole app, so a refusal that is only
// "come back in a moment" must not leave Studio on a spinner: retry, wait as long as the server says.

export const MAX_STATUS_RETRIES = 4;

const FIRST_BACKOFF_MS = 1_000;
const MAX_BACKOFF_MS = 8_000;
const MAX_WAIT_MS = 60_000;
const TOO_MANY_REQUESTS = 429;
const SERVER_ERROR = 500;

interface Refusal {
  response?: { status?: number; headers?: Record<string, unknown> };
}

const refusalOf = (error: unknown) => (error as Refusal).response;

export function shouldRetryStatus(failureCount: number, error: unknown): boolean {
  if (failureCount >= MAX_STATUS_RETRIES) return false;
  const status = refusalOf(error)?.status;
  return status === undefined || status === TOO_MANY_REQUESTS || status >= SERVER_ERROR;
}

function retryAfterMs(error: unknown): number | undefined {
  const raw = refusalOf(error)?.headers?.['retry-after'];
  if (typeof raw !== 'string' || !/^\d+$/.test(raw)) return undefined;
  return Math.min(Number(raw) * 1_000, MAX_WAIT_MS);
}

export function statusRetryDelay(failureCount: number, error: unknown): number {
  return retryAfterMs(error) ?? Math.min(FIRST_BACKOFF_MS * 2 ** failureCount, MAX_BACKOFF_MS);
}
