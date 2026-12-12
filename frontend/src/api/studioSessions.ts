import { api } from './client';

// The caller's own Studio browser sessions (EXC-990). The id is random; the token never leaves the server.
export interface StudioSession {
  id: string;
  // How it signed in: login, two-step, registration, oauth-google, oauth-github.
  method: string;
  // The IPv4 /24 or IPv6 /48 it signed in from; absent for sessions older than the list.
  network?: string;
  // A browser-and-system label such as "Firefox on Linux".
  agent?: string;
  createdAt: string;
  lastUsed?: string;
  expiresAt?: string;
  current: boolean;
}

export const listSessions = async (): Promise<StudioSession[]> =>
  (await api.get<{ sessions: StudioSession[] }>('/auth/sessions/')).data.sessions ?? [];

export const revokeSession = async (id: string): Promise<void> => {
  await api.delete(`/auth/sessions/${encodeURIComponent(id)}`);
};

export const revokeOtherSessions = async (): Promise<number> =>
  (await api.post<{ ended: number }>('/auth/sessions/revoke-others')).data.ended ?? 0;
