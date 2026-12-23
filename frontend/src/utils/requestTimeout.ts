import { isAxiosError } from 'axios';

// Axios gives up with ECONNABORTED and "timeout of Nms exceeded"; an abort by the browser shares the code only.
export const timedOut = (err: unknown): boolean =>
  isAxiosError(err) && !err.response && (err.code === 'ETIMEDOUT' || (err.code === 'ECONNABORTED' && err.message.startsWith('timeout')));

// The server may well have carried on, so nothing here says the call failed.
export const tookTooLong = (fallback: string): string =>
  `${fallback}: the request took too long. It may still be running, so check before you try again.`;
