import { useEffect, useState } from 'react';
import { useNavigate, useSearchParams } from 'react-router-dom';
import { api } from '../api/client';
import { AuthAlert, AuthButton, AuthHeading, AuthLink } from '../components/auth/v2/AuthParts';
import { NewPasswordFields, newPasswordReady } from '../components/auth/NewPasswordFields';

// Asks the server once whether the emailed link can still be used. Only an
// answer of "not valid" counts: a check that could not run keeps the form, and
// the confirm decides.
function useResetLinkExpired(token: string): boolean {
  const [expired, setExpired] = useState(false);
  useEffect(() => {
    if (!token) return;
    let current = true;
    api.post<{ valid?: boolean }>('/email/reset/check', { token })
      .then(({ data }) => { if (current && data?.valid === false) setExpired(true); })
      .catch(() => { /* keep the form */ });
    return () => { current = false; };
  }, [token]);
  return expired;
}

export function ResetPasswordPage() {
  const [searchParams] = useSearchParams();
  const token = searchParams.get('token') ?? '';
  const [password, setPassword] = useState('');
  const [confirm, setConfirm] = useState('');
  const [error, setError] = useState<string | null>(token ? null : 'This reset link is incomplete.');
  const [loading, setLoading] = useState(false);
  const [revokedTokens, setRevokedTokens] = useState<number | null>(null);
  const [username, setUsername] = useState('');
  const expired = useResetLinkExpired(token);
  const navigate = useNavigate();

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!token || !newPasswordReady(password, confirm)) return;
    setError(null);
    setLoading(true);
    try {
      const { data } = await api.post<{ accessTokensRevoked?: number; username?: string }>('/email/reset/confirm', { token, newPassword: password });
      setUsername(data?.username ?? '');
      setRevokedTokens(data?.accessTokensRevoked ?? 0);
    } catch (err: unknown) {
      const axiosErr = err as { response?: { data?: { error?: string } } };
      setError(axiosErr.response?.data?.error || 'Could not reset your password.');
    } finally {
      setLoading(false);
    }
  };

  if (revokedTokens !== null) {
    return (
      <div data-testid="password-reset" className="flex flex-col gap-4">
        <AuthHeading title="Password updated" />
        <p data-testid="tokens-revoked" className="m-0 text-text-tertiary">
          Every session on this account was signed out.
          {revokedTokens > 0 && ` ${revokedTokens} personal access ${revokedTokens === 1 ? 'token was' : 'tokens were'} revoked; create new ones for your scripts and CI.`}
        </p>
        {username && (
          <p data-testid="sign-in-as" className="m-0 text-text-tertiary">
            Sign in as <span className="font-medium text-text-primary">{username}</span> or with your e-mail.
          </p>
        )}
        <AuthLink to="/login">Sign in</AuthLink>
      </div>
    );
  }
  if (expired) {
    return (
      <div data-testid="reset-link-expired" className="flex flex-col gap-4">
        <AuthHeading title="This link has expired or was already used" subtitle="Ask for a new link and use it within the hour." />
        <AuthButton type="button" label="Ask for a new link" onClick={() => navigate('/forgot-password')} />
      </div>
    );
  }
  return (
    <form onSubmit={handleSubmit} className="flex flex-col gap-4">
      <AuthHeading title="Choose a new password" />
      {error && <AuthAlert>{error}</AuthAlert>}
      <NewPasswordFields id="new-password" label="New password" password={password} confirm={confirm}
        onPasswordChange={setPassword} onConfirmChange={setConfirm} disabled={loading || !token} />
      <AuthButton type="submit" disabled={loading || !token || !newPasswordReady(password, confirm)} busy={loading} label="Set password" />
    </form>
  );
}
