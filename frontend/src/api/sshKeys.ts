import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from './client';

// The signed-in person's own SSH keys (EXC-966).
export interface SshKey {
  readonly id: string;
  readonly name: string;
  readonly algorithm: string;
  readonly fingerprint: string;
  readonly createdAt: string;
  readonly expiresAt?: string;
  readonly lastUsedAt?: string;
  readonly lastUsedIp?: string;
}

export interface SshKeyList {
  readonly keys: readonly SshKey[];
  // How an add is confirmed: with the password, or by mail for an account that has none.
  readonly addConfirmation: 'password' | 'email';
}

export interface SshChallenge {
  readonly challenge: string;
  readonly namespace: string;
  readonly fingerprint: string;
  readonly expiresAt: string;
}

export interface SshKeyAdd {
  readonly publicKey: string;
  readonly name: string;
  readonly challenge: string;
  readonly signature: string;
  readonly password?: string;
  readonly code?: string;
  readonly recoveryCode?: string;
  readonly expiresAt?: string;
  readonly noExpiry?: boolean;
}

export const SSH_KEYS_PATH = '/account/ssh-keys';
export const SSH_KEY_CONFIRM_PATH = `${SSH_KEYS_PATH}/confirm`;
const LIST_KEY = ['ssh-keys'];

export const useSshKeys = () =>
  useQuery({ queryKey: LIST_KEY, queryFn: async () => (await api.get<SshKeyList>('/auth/ssh-keys/')).data });

export const requestSshChallenge = async (publicKey: string): Promise<SshChallenge> =>
  (await api.post<SshChallenge>('/auth/ssh-keys/challenge', { publicKey })).data;

// True when the key waits for the mailed link.
export const addSshKey = async (body: SshKeyAdd): Promise<boolean> =>
  (await api.post('/auth/ssh-keys/', body)).status === 202;

export const confirmSshKey = async (token: string): Promise<SshKey> =>
  (await api.post<SshKey>('/auth/ssh-keys/confirm', { token })).data;

export function useRefreshSshKeys() {
  const client = useQueryClient();
  return () => client.invalidateQueries({ queryKey: LIST_KEY });
}

export function useRevokeSshKey() {
  const client = useQueryClient();
  return useMutation({
    mutationFn: async (id: string) => { await api.delete(`/auth/ssh-keys/${encodeURIComponent(id)}`); },
    onSettled: () => client.invalidateQueries({ queryKey: LIST_KEY }),
  });
}

// A confirm link opened signed out keeps its token in this tab for one sign-in, never past the 30 minutes
// the link works.
const HELD_KEY = 'ssh-key-confirm';
const LINK_LIFETIME_MS = 30 * 60 * 1000;

export function holdSshKeyToken(token: string): void {
  if (heldSshKeyToken() === token) return;
  sessionStorage.setItem(HELD_KEY, JSON.stringify({ token, at: Date.now() }));
}

export const forgetSshKeyToken = (): void => sessionStorage.removeItem(HELD_KEY);

export function heldSshKeyToken(): string {
  try {
    const { token, at } = JSON.parse(sessionStorage.getItem(HELD_KEY) ?? '{}') as { token?: unknown; at?: unknown };
    return typeof token === 'string' && typeof at === 'number' && Date.now() - at < LINK_LIFETIME_MS ? token : '';
  } catch {
    return '';
  }
}
