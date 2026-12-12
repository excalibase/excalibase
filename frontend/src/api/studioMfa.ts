import { api } from './client';
import type { AuthUser } from '../stores/auth-store';

// Studio's two-step sign-in (EXC-14). The server answers a password sign-in
// with `mfaRequired` and an interim token when the account has it on.
export interface MfaChallenge {
  mfaRequired: true;
  mfaToken: string;
  expiresIn: number;
}

// One code from the authenticator, or one recovery code; never both.
export type SecondFactor = { code: string } | { recoveryCode: string };

export interface Enrollment {
  secret: string;
  otpauthUri: string;
}

export const isMfaChallenge = (body: unknown): body is MfaChallenge =>
  (body as { mfaRequired?: unknown } | null)?.mfaRequired === true;

export interface SignedIn {
  user: AuthUser;
  // What a provider sign-in held back until the code was right: {joined: '1'} or {invite_error: '...'}.
  outcome?: Record<string, string>;
}

// mfaToken is empty after a provider sign-in: the server holds it in a cookie.
export const completeSignIn = async (mfaToken: string, factor: SecondFactor): Promise<SignedIn> =>
  (await api.post<SignedIn>('/auth/login/mfa', { ...(mfaToken ? { mfaToken } : {}), ...factor })).data;

// recoveryCodesLeft is there only while two-step sign-in is on.
export interface TwoStepStatus {
  enabled: boolean;
  recoveryCodesLeft?: number;
}

export const getTwoStepStatus = async (): Promise<TwoStepStatus> =>
  (await api.get<TwoStepStatus>('/auth/mfa/')).data;

// The password and a code from the app (never a recovery code) replace every recovery code; the new ones show once.
export const regenerateRecoveryCodes = async (password: string, code: string): Promise<string[]> =>
  (await api.post<{ recoveryCodes: string[] }>('/auth/mfa/recovery-codes', { password, code })).data.recoveryCodes;

// Both steps of set-up ask for the account password again, so a stolen session cannot switch it on.
export const startEnrollment = async (password: string): Promise<Enrollment> =>
  (await api.post<Enrollment>('/auth/mfa/enroll', { password })).data;

export const confirmEnrollment = async (password: string, code: string): Promise<string[]> =>
  (await api.post<{ recoveryCodes: string[] }>('/auth/mfa/enroll/confirm', { password, code })).data.recoveryCodes;

export const disableTwoStep = async (factor: SecondFactor): Promise<void> => {
  await api.post('/auth/mfa/disable', factor);
};

export const resetTwoStep = async (userId: string): Promise<void> => {
  await api.post(`/auth/users/${encodeURIComponent(userId)}/mfa/reset`);
};
