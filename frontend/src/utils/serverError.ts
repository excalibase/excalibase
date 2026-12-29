import { isAxiosError } from 'axios';
import { TOOK_TOO_LONG, timedOut, tookTooLong } from './requestTimeout';

interface FailedResponse {
  status?: number;
  data?: unknown;
}

// The bare words the control plane refuses a role with; on their own they tell a person nothing.
const ROLE_REFUSALS = new Set(['forbidden', 'insufficient project role', 'insufficient org role', 'insufficient permissions']);
const ROLE_REFUSED = 'Your role does not allow this. An organization Admin can change your role.';

// What failed, then the caller's words. A fallback that names the action ("Could not save") takes what
// failed after it; one that is already a sentence follows it, so the two are not glued together.
const sentence = (fallback: string) => fallback.endsWith('.');
const failedBecause = (fallback: string, cause: string, next = '') =>
  sentence(fallback)
    ? `${cause.charAt(0).toUpperCase()}${cause.slice(1)}. ${fallback}`
    : `${fallback}: ${cause}.${next}`;

// A call that keeps its answer as text (a function's test call) keeps a refusal as text too.
function refusalBody(data: unknown): unknown {
  if (typeof data !== 'string') return data;
  try {
    return JSON.parse(data);
  } catch {
    return undefined; // not the API's own refusal, such as a proxy's page
  }
}

// What a user reads when a call fails. The API answers refusals as
// {"error": "<reason>"}; that reason is shown as is, except a bare role refusal. Axios's own text
// ("Request failed with status code 400") never reaches the screen.
export function serverErrorMessage(err: unknown, fallback: string): string {
  const response = (err as { response?: FailedResponse } | null | undefined)?.response;
  if (response) {
    const reason = (refusalBody(response.data) as { error?: unknown } | null | undefined)?.error;
    if (response.status === 403 && typeof reason === 'string' && ROLE_REFUSALS.has(reason)) return ROLE_REFUSED;
    if (typeof reason === 'string' && reason.trim() !== '') return reason;
    if ((response.status ?? 0) >= 500) return failedBecause(fallback, 'the server hit an error', ' Try again in a moment.');
    return fallback;
  }
  // A sentence such as "Nothing was changed" cannot be promised for a call that may still be running.
  if (timedOut(err)) return sentence(fallback) ? TOOK_TOO_LONG : tookTooLong(fallback);
  if (isAxiosError(err)) return failedBecause(fallback, 'the server could not be reached');
  if (err instanceof Error && err.message) return err.message;
  return fallback;
}

// The HTTP status a failed call was answered with, if it was answered.
export function serverErrorStatus(err: unknown): number | undefined {
  return (err as { response?: FailedResponse } | null | undefined)?.response?.status;
}

// The machine-readable code a refusal carries ({"code": "..."}), if any, so a
// page can offer the way forward that fits it.
export function serverErrorCode(err: unknown): string | undefined {
  const response = (err as { response?: FailedResponse } | null | undefined)?.response;
  const code = (response?.data as { code?: unknown } | undefined)?.code;
  return typeof code === 'string' && code !== '' ? code : undefined;
}
