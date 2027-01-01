import { keepPreviousData, useQuery } from '@tanstack/react-query';
import { serverErrorMessage, serverErrorStatus } from '../utils/serverError';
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
  return serverErrorStatus(err) === 429 ? 'Too many requests. Wait a while and try again.' : serverErrorMessage(err, fallback);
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

// After an undo of a change of address, the access changes the account made since shortly before the
// change and the undo did not roll back, listed for the owner to review.
export type AccessChangeKind =
  | 'member_kept'
  | 'org_access'
  | 'project_member'
  | 'project_role'
  | 'policy_edit'
  | 'service_account_enabled'
  | 'service_account_disabled';

export interface AccessChangeListed {
  kind: AccessChangeKind;
  orgId: string;
  orgName: string;
  subject: string;
  at: string;
}

// One page of the list, newest first; total and counts cover the whole list the undo recorded.
export interface UndoReview {
  revertedAt: string;
  since: string;
  total: number;
  counts: Partial<Record<AccessChangeKind, number>>;
  offset: number;
  limit: number;
  changes: AccessChangeListed[];
}

export const UNDO_REVIEW_PAGE_SIZE = 50;

export const undoReviewQueryKey = (offset: number) => ['email-change-undone', offset] as const;

export const useUndoReview = (offset: number) =>
  useQuery({
    queryKey: undoReviewQueryKey(offset),
    queryFn: async () =>
      (await api.get<{ undone?: UndoReview | null }>('/auth/email-change/undone', { params: { offset, limit: UNDO_REVIEW_PAGE_SIZE } })).data
        .undone ?? null,
    placeholderData: keepPreviousData,
  });

// The links carry their token in the fragment, which never reaches a server log.
export const tokenFromFragment = (hash: string): string => new URLSearchParams(hash.replace(/^#/, '')).get('token') ?? '';

export const EMAIL_CHANGE_CONFIRM_PATH = '/account/email-change/confirm';
const HELD_CONFIRM_KEY = 'email-change-confirm';

// A confirm link opened signed out, or with a session that turns out to have expired, keeps its token
// in this tab for one sign-in, and never past the hour the link works.
const CONFIRM_LINK_LIFETIME_MS = 60 * 60 * 1000;

// Holding the token already held keeps its first time, so a second 401 cannot stretch its hour.
export const holdConfirmToken = (token: string): void => {
  if (readHeld()?.token === token) return;
  sessionStorage.setItem(HELD_CONFIRM_KEY, JSON.stringify({ token, at: Date.now() }));
};

export const forgetHeldConfirmToken = (): void => sessionStorage.removeItem(HELD_CONFIRM_KEY);

function readHeld(): { token: string; at: number } | null {
  try {
    const held: unknown = JSON.parse(sessionStorage.getItem(HELD_CONFIRM_KEY) ?? 'null');
    if (typeof held !== 'object' || held === null) return null;
    const { token, at } = held as { token?: unknown; at?: unknown };
    return typeof token === 'string' && token !== '' && typeof at === 'number' ? { token, at } : null;
  } catch {
    return null;
  }
}

export const heldConfirmToken = (): string => {
  const held = readHeld();
  if (held && Date.now() - held.at < CONFIRM_LINK_LIFETIME_MS) return held.token;
  forgetHeldConfirmToken();
  return '';
};

export const confirmTokenHeld = (): boolean => heldConfirmToken() !== '';
