import { useState } from 'react';
import { useNavigate, Link, useSearchParams } from 'react-router-dom';
import { api } from '../api/client';
import { useAuthStore, type AuthUser } from '../stores/auth-store';
import { ResendVerification } from '../components/auth/ResendVerification';
import { ProviderButtons, ProviderRefusal } from '../components/auth/ProviderSignIn';
import { SecondStepForm } from '../components/auth/SecondStepForm';
import { isMfaChallenge, type MfaChallenge } from '../api/studioMfa';
import { AuthAlert, AuthButton, AuthHeading, AuthLink, AuthNotice, useAuthInput, useAuthLabel } from '../components/auth/v2/AuthParts';
import { useAuthV2 } from '../components/auth/v2/AuthLook';
import { useDocumentTitle } from '../hooks/useDocumentTitle';
import { confirmTokenHeld, EMAIL_CHANGE_CONFIRM_PATH, forgetHeldConfirmToken } from '../api/account';

interface LoginResponse {
  user: AuthUser;
}

export function LoginPage() {
  useDocumentTitle('Login');
  const navigate = useNavigate();
  const v2 = useAuthV2();
  const input = useAuthInput();
  const label = useAuthLabel();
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
      navigate(confirmTokenHeld() ? EMAIL_CHANGE_CONFIRM_PATH : '/', { replace: true });
      return;
    }
    // This sign-in is for the invite, not the change of address.
    forgetHeldConfirmToken();
    try {
      await api.post('/orgs/invites/accept', { token: inviteToken });
      navigate('/orgs', { replace: true });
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

  const providers = <ProviderButtons invite={inviteToken || undefined} />;
  const registerPath = inviteToken ? `/register?invite=${encodeURIComponent(inviteToken)}` : '/register';
  return (
    <div className={v2 ? 'flex flex-col gap-4' : undefined}>
      <AuthHeading title="Sign in" subtitle={v2 ? 'Welcome back. Pick up where you left off.' : 'Enter your credentials to continue'} />

      <ProviderRefusal reason={oauthError} />

      {confirmTokenHeld() && (
        <output className="block px-4 py-3 rounded-lg bg-purple-500/10 border border-purple-500/30 text-sm text-text-secondary">
          Sign in as the account that asked for the change of address, and the new address will be confirmed.
        </output>
      )}

      {v2 && providers}

      <form onSubmit={handleSubmit} className={v2 ? 'flex flex-col gap-3.5' : 'space-y-5'}>
        {unverified && (
          <AuthNotice testId="email-not-verified">
            <p>Confirm your email address before signing in. Use the link we sent you, or ask for a new one.</p>
            <ResendVerification initialEmail={username.includes('@') ? username.trim() : undefined} />
          </AuthNotice>
        )}

        {error && <AuthAlert>{error}</AuthAlert>}

        <div className={v2 ? 'flex flex-col gap-4' : 'space-y-4'}>
          <div className={v2 ? 'flex flex-col gap-1.5' : undefined}>
            <label htmlFor="username" className={label}>Username or e-mail</label>
            <input id="username" type="text" autoComplete="username" value={username} onChange={(e) => setUsername(e.target.value)}
              className={input} placeholder="you@company.com" disabled={loading} />
          </div>

          <div className={v2 ? 'flex flex-col gap-1.5' : undefined}>
            <div className={v2 ? 'flex items-baseline justify-between' : undefined}>
              <label htmlFor="password" className={label}>Password</label>
              {v2 && <Link to="/forgot-password" className="text-[13px] text-purple-400 hover:text-purple-300">Forgot password?</Link>}
            </div>
            <input id="password" type="password" autoComplete="current-password" value={password} onChange={(e) => setPassword(e.target.value)}
              className={input} placeholder="Enter password" disabled={loading} />
            {!v2 && (
              <div className="mt-1.5 text-right">
                <Link to="/forgot-password" className="text-sm text-purple-400 hover:text-purple-300 transition-colors">Forgot password?</Link>
              </div>
            )}
          </div>
        </div>

        <AuthButton type="submit" disabled={loading} busy={loading} label="Sign in" busyLabel="Signing in..." />
      </form>

      {!v2 && providers}

      <p className={v2 ? 'm-0 text-center text-text-tertiary' : 'text-center text-sm text-text-secondary'}>
        {v2 ? 'New here? ' : "Don't have an account? "}
        <AuthLink to={registerPath}>{v2 ? 'Create an account' : 'Register'}</AuthLink>
      </p>
    </div>
  );
}
