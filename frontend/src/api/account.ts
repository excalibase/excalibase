import { useQuery } from '@tanstack/react-query';
import { api } from './client';

// The signed-in person, as GET /api/auth/me reports them.
export interface Me {
  id: string;
  username: string;
  email: string;
  role: string;
  emailVerifiedAt?: string;
}

export interface ResetSent {
  expiresInMinutes?: number;
}

export const useMe = () =>
  useQuery({ queryKey: ['me'], queryFn: async () => (await api.get<Me>('/auth/me')).data, staleTime: 30_000 });

// The same mail the sign-in page's "Forgot password" sends: the password itself is set on the emailed link's page.
export const sendPasswordReset = async (email: string): Promise<ResetSent> =>
  (await api.post<ResetSent>('/email/reset/send', { email })).data ?? {};

export const sendVerificationEmail = async (): Promise<void> => {
  await api.post('/email/verify/send');
};

export function mailFailure(err: unknown, fallback: string): string {
  const status = (err as { response?: { status?: number } }).response?.status;
  return status === 429 ? 'Too many requests. Wait a while and try again.' : fallback;
}

// In-app password and address changes (EXC-988). Both ask for the password again and, with
// two-step sign-in on, a code; the server then ends the other sessions and sets a fresh cookie.
export interface PasswordChange {
  currentPassword: string;
  newPassword: string;
  code?: string;
  revokeAccessKeys: boolean;
}

export const changePassword = async (change: PasswordChange): Promise<{ accessTokensRevoked: number }> =>
  (await api.post<{ accessTokensRevoked: number }>('/auth/password', change)).data;

export interface PendingEmailChange {
  newEmail: string;
  expiresAt: string;
}

export const useEmailChange = () =>
  useQuery({
    queryKey: ['email-change'],
    queryFn: async () => (await api.get<{ pending: PendingEmailChange | null }>('/auth/email-change')).data.pending,
  });

export const requestEmailChange = async (newEmail: string, password: string, code?: string): Promise<void> => {
  await api.post('/auth/email-change', { newEmail, password, ...(code ? { code } : {}) });
};

export const cancelEmailChange = async (): Promise<void> => {
  await api.delete('/auth/email-change');
};

export const confirmEmailChange = async (token: string): Promise<{ email: string }> =>
  (await api.post<{ email: string }>('/auth/email-change/confirm', { token })).data;

export const revertEmailChange = async (token: string): Promise<void> => {
  await api.post('/auth/email-change/revert', { token });
};

// The links carry their token in the fragment, which never reaches a server log.
export const tokenFromFragment = (hash: string): string => new URLSearchParams(hash.replace(/^#/, '')).get('token') ?? '';

export const EMAIL_CHANGE_CONFIRM_PATH = '/account/email-change/confirm';
const HELD_CONFIRM_KEY = 'email-change-confirm';

// A confirm link opened signed out keeps its token in this tab for one sign-in, never longer.
export const holdConfirmToken = (token: string): void => sessionStorage.setItem(HELD_CONFIRM_KEY, token);
export const heldConfirmToken = (): string => sessionStorage.getItem(HELD_CONFIRM_KEY) ?? '';
export const confirmTokenHeld = (): boolean => heldConfirmToken() !== '';
export const forgetHeldConfirmToken = (): void => sessionStorage.removeItem(HELD_CONFIRM_KEY);
