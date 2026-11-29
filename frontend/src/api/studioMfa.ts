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

// mfaToken is empty after a provider sign-in: the server holds it in a cookie.
export const completeSignIn = async (mfaToken: string, factor: SecondFactor): Promise<AuthUser> =>
  (await api.post<{ user: AuthUser }>('/auth/login/mfa', { ...(mfaToken ? { mfaToken } : {}), ...factor })).data.user;

export const getTwoStepStatus = async (): Promise<boolean> =>
  (await api.get<{ enabled: boolean }>('/auth/mfa/')).data.enabled;

export const startEnrollment = async (): Promise<Enrollment> =>
  (await api.post<Enrollment>('/auth/mfa/enroll')).data;

export const confirmEnrollment = async (code: string): Promise<string[]> =>
  (await api.post<{ recoveryCodes: string[] }>('/auth/mfa/enroll/confirm', { code })).data.recoveryCodes;

export const disableTwoStep = async (factor: SecondFactor): Promise<void> => {
  await api.post('/auth/mfa/disable', factor);
};

export const resetTwoStep = async (userId: string): Promise<void> => {
  await api.post(`/auth/users/${encodeURIComponent(userId)}/mfa/reset`);
};
