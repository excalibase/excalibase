import { useState } from 'react';
import { useNavigate, Link, useSearchParams } from 'react-router-dom';
import { api } from '../api/client';
import { useAuthStore, type AuthUser } from '../stores/auth-store';
import { ResendVerification } from '../components/auth/ResendVerification';
import { ProviderButtons, ProviderRefusal } from '../components/auth/ProviderSignIn';
import { LegalConsent } from '../components/auth/LegalConsent';
import { SecondStepForm } from '../components/auth/SecondStepForm';
import { isMfaChallenge, type MfaChallenge } from '../api/studioMfa';
import { AuthAlert, AuthButton, AuthHeading, AuthLink, AuthNotice, AUTH_INPUT, AUTH_LABEL } from '../components/auth/v2/AuthParts';
import { useDocumentTitle } from '../hooks/useDocumentTitle';
import { confirmTokenHeld, forgetHeldConfirmToken } from '../api/account';
import { afterSignInPath } from '../utils/afterSignIn';

interface LoginResponse {
  user: AuthUser;
}

export function LoginPage() {
  useDocumentTitle('Login');
  const navigate = useNavigate();
  const setAuth = useAuthStore((s) => s.setAuth);
  const [searchParams] = useSearchParams();
  const inviteToken = searchParams.get('invite') ?? '';
  const oauthError = searchParams.get('oauth_error');

  const [username, setUsername] = useState('');
  const [password, setPassword] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(false);
  const [unverified, setUnverified] = useState(false);
  // Set when the password was right and the account asks for a second step.
  const [mfaToken, setMfaToken] = useState<string | null>(null);

  // Everything after a session exists: the invite, if the person came with one, then home.
  const enter = async (user: AuthUser) => {
    // The server set the httpOnly session cookie on this response; only the
    // profile is kept here.
    setAuth(user);
    if (!inviteToken) {
      navigate(afterSignInPath(), { replace: true });
      return;
    }
    // This sign-in is for the invite, not the change of address.
    forgetHeldConfirmToken();
    try {
      const accepted = await api.post<{ orgId?: string }>('/orgs/invites/accept', { token: inviteToken });
      navigate('/orgs', { replace: true, state: { joinedOrgId: accepted.data?.orgId ?? '' } });
    } catch (err: unknown) {
      const axiosErr = err as { response?: { data?: { error?: string } } };
      setMfaToken(null);
      setError(axiosErr.response?.data?.error || 'Could not accept the invite');
    }
  };

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    setError(null);
    setUnverified(false);

    if (!username.trim() || !password.trim()) {
      setError('Username or e-mail and password are required');
      return;
    }

    setLoading(true);
    try {
      const response = await api.post<LoginResponse | MfaChallenge>('/auth/login', {
        username: username.trim(),
        password,
      });
      if (isMfaChallenge(response.data)) {
        setMfaToken(response.data.mfaToken);
        return;
      }
      await enter(response.data.user);
    } catch (err: unknown) {
      const axiosErr = err as { response?: { status?: number; data?: { error?: string; code?: string } } };
      if (axiosErr.response?.data?.code === 'email_not_verified') {
        setUnverified(true);
      } else if (axiosErr.response?.status === 401) {
        setError('Invalid username, e-mail or password');
      } else {
        setError(axiosErr.response?.data?.error || 'Login failed. Please try again.');
      }
    } finally {
      setLoading(false);
    }
  };

  if (mfaToken !== null) return <SecondStepForm mfaToken={mfaToken} onSignedIn={({ user }) => enter(user)} />;

  const providers = <ProviderButtons invite={inviteToken || undefined} note={<LegalConsent />} />;
  const registerPath = inviteToken ? `/register?invite=${encodeURIComponent(inviteToken)}` : '/register';
  return (
    <div className="flex flex-col gap-4">
      <AuthHeading title="Sign in" subtitle="Welcome back. Pick up where you left off." />
      <p className="m-0 text-[13px] font-medium text-purple-400">You vibe, we care.</p>

      <ProviderRefusal reason={oauthError} />

      {confirmTokenHeld() && (
        <output className="block px-4 py-3 rounded-lg bg-purple-500/10 border border-purple-500/30 text-sm text-text-secondary">
          Sign in as the account that asked for the change of address, and the new address will be confirmed.
        </output>
      )}

      {providers}

      <form onSubmit={handleSubmit} className="flex flex-col gap-3.5">
        {unverified && (
          <AuthNotice testId="email-not-verified">
            <p>Confirm your email address before signing in. Use the link we sent you, or ask for a new one.</p>
            <ResendVerification initialEmail={username.includes('@') ? username.trim() : undefined} />
          </AuthNotice>
        )}

        {error && <AuthAlert>{error}</AuthAlert>}

        <div className="flex flex-col gap-4">
          <div className="flex flex-col gap-1.5">
            <label htmlFor="username" className={AUTH_LABEL}>Username or e-mail</label>
            <input id="username" type="text" autoComplete="username" value={username} onChange={(e) => setUsername(e.target.value)}
              className={AUTH_INPUT} placeholder="you@company.com" disabled={loading} />
          </div>

          <div className="flex flex-col gap-1.5">
            <div className="flex items-baseline justify-between">
              <label htmlFor="password" className={AUTH_LABEL}>Password</label>
              <Link to="/forgot-password" className="text-[13px] text-purple-400 hover:text-purple-300">Forgot password?</Link>
            </div>
            <input id="password" type="password" autoComplete="current-password" value={password} onChange={(e) => setPassword(e.target.value)}
              className={AUTH_INPUT} placeholder="Enter password" disabled={loading} />
          </div>
        </div>

        <AuthButton type="submit" disabled={loading} busy={loading} label="Sign in" busyLabel="Signing in..." />
      </form>

      <p className="m-0 text-center text-text-tertiary">
        New here?{' '}
        <AuthLink to={registerPath}>Create an account</AuthLink>
      </p>
    </div>
  );
}
