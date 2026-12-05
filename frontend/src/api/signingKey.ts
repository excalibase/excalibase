import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from './client';
import { EMERGENCY_WORD } from '../utils/signingKeyView';

export { EMERGENCY_WORD };

// The token-signing key ring as the platform shows it (EXC-17): key ids and times, never key material.
export interface RingKey { kid: string; at: string }
export interface AuthPodKeys { pod: string; kids?: string[]; error?: string; unexpected?: string[] }
export interface SigningKeyStatus {
  current: RingKey;
  staged?: RingKey;
  previous?: RingKey;
  retire_after?: string;
  authPods?: AuthPodKeys[];
  warnings?: string[];
}

export type SigningKeyOp = 'stage' | 'promote' | 'retire' | 'emergency' | 'mirror-legacy';

const BASE = '/admin/signing-key';
const STATUS_KEY = ['admin', 'signing-key'] as const;
const FALLBACK = 'The request failed. Nothing is known to have changed; check the server log.';

export const getSigningKeyStatus = async () => (await api.get<SigningKeyStatus>(`${BASE}/status`)).data;

export const runSigningKeyOp = async (op: SigningKeyOp) =>
  (await api.post<SigningKeyStatus>(`${BASE}/${op}`, op === 'emergency' ? { confirm: EMERGENCY_WORD } : undefined)).data;

// What the operator is told: the server's own words for a refusal (an action out of order) and for a half-done
// rotation they must repair; anything else is a fixed sentence, because the rest is the server's to log.
export function signingKeyProblem(error: unknown): string {
  const response = (error as { response?: { status?: number; data?: { error?: string } } } | null)?.response;
  const text = response?.data?.error;
  if (text && (response?.status === 409 || response?.status === 400 || text.includes('run mirror-legacy'))) return text;
  return FALLBACK;
}

export const useSigningKeyStatus = () =>
  useQuery({ queryKey: STATUS_KEY, queryFn: getSigningKeyStatus, staleTime: 10_000, retry: false });

export function useSigningKeyOp() {
  const client = useQueryClient();
  return useMutation({
    mutationFn: runSigningKeyOp,
    // The answer is the new status; the audit rows are read again too, since the attempt wrote one.
    onSettled: () => {
      void client.invalidateQueries({ queryKey: STATUS_KEY });
      void client.invalidateQueries({ queryKey: ['admin', 'audit'] });
    },
  });
}
