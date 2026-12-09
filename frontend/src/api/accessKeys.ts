import { useMutation, useQueryClient } from '@tanstack/react-query';
import { api } from './client';
import { TOKENS_KEY, type AccessToken, type CreatedAccessToken } from './accessTokens';

// The server lets one person hold two active access keys; the list does not say so.
export const MAX_ACTIVE_KEYS = 2;
// A key this close to its end cannot be rotated, and a rotated key's grace is at most this long.
const ENDING_WINDOW_MS = 60 * 60 * 1000;

export type KeyStatus = 'active' | 'ending' | 'expired';

export const GRACE_CHOICES = [
  { seconds: 0, label: 'Stop the old key now' },
  { seconds: 900, label: 'Keep the old key for 15 minutes' },
  { seconds: 3600, label: 'Keep the old key for 1 hour' },
];

export function keyStatus(expiresAt: string | null | undefined, now = Date.now()): KeyStatus {
  if (!expiresAt) return 'active';
  const left = Date.parse(expiresAt) - now;
  if (left <= 0) return 'expired';
  return left <= ENDING_WINDOW_MS ? 'ending' : 'active';
}

export function activeKeyCount(tokens: readonly AccessToken[], now = Date.now()): number {
  return tokens.filter((t) => t.accessKeyId && keyStatus(t.expiresAt, now) !== 'expired').length;
}

// What the screen holds about a key that was just issued, until it is closed.
export interface IssuedKey {
  readonly keyId: string;
  readonly secret: string;
  readonly bearer: string;
  readonly isLegacy: boolean;
  readonly name: string;
  readonly expiresAt?: string | null;
}

export function toIssuedKey(created: CreatedAccessToken): IssuedKey {
  const { accessKeyId, secretAccessKey } = created;
  // A server that cannot hold access keys issues a legacy token instead.
  const credential = accessKeyId && secretAccessKey
    ? { keyId: accessKeyId, secret: secretAccessKey, bearer: `${accessKeyId}.${secretAccessKey}`, isLegacy: false }
    : { keyId: created.prefix, secret: created.token, bearer: created.token, isLegacy: true };
  return {
    ...credential,
    name: created.name,
    expiresAt: created.expiresAt,
  };
}

export function useRotateAccessKey() {
  const client = useQueryClient();
  return useMutation({
    // The response carries the new secret: drop it from the mutation cache at once.
    gcTime: 0,
    mutationFn: async ({ id, graceSeconds }: { id: string; graceSeconds: number }) =>
      (await api.post<CreatedAccessToken>(`/auth/tokens/${encodeURIComponent(id)}/rotate`, { graceSeconds })).data,
    onSuccess: () => client.invalidateQueries({ queryKey: TOKENS_KEY }),
  });
}

interface HttpFailure {
  response?: { status?: number; data?: { error?: string }; headers?: Record<string, string> };
}

// The server words its own 409 refusals plainly (two keys held, about to
// expire, grace over the limit), so they are shown as sent.
export function keyErrorText(err: unknown, fallback: string): string {
  const response = (err as HttpFailure)?.response;
  const sent = response?.data?.error;
  if (response?.status === 429) {
    const wait = Number(response.headers?.['retry-after']);
    const when = Number.isInteger(wait) && wait > 0 ? `${wait} seconds` : 'a minute';
    return `Too many requests. Wait ${when}, then try again.`;
  }
  if (response?.status === 503) return 'Access keys are unavailable on this server right now. Try again later.';
  return sent || fallback;
}
