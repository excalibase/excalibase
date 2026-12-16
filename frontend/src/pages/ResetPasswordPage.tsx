import { useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import { api } from '../api/client';
import { AuthAlert, AuthButton, AuthHeading, AuthLink } from '../components/auth/v2/AuthParts';
import { useAuthV2 } from '../components/auth/v2/AuthLook';
import { NewPasswordFields, newPasswordReady } from '../components/auth/NewPasswordFields';

export function ResetPasswordPage() {
  const v2 = useAuthV2();
  const [searchParams] = useSearchParams();
  const token = searchParams.get('token') ?? '';
  const [password, setPassword] = useState('');
  const [confirm, setConfirm] = useState('');
  const [error, setError] = useState<string | null>(token ? null : 'This reset link is incomplete.');
  const [loading, setLoading] = useState(false);
  const [revokedTokens, setRevokedTokens] = useState<number | null>(null);
  const [username, setUsername] = useState('');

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
      <div data-testid="password-reset" className={v2 ? 'flex flex-col gap-4' : 'space-y-4'}>
        <AuthHeading title="Password updated" />
        <p data-testid="tokens-revoked" className={v2 ? 'm-0 text-text-tertiary' : 'text-sm text-text-secondary'}>
          Every session on this account was signed out.
          {revokedTokens > 0 && ` ${revokedTokens} personal access ${revokedTokens === 1 ? 'token was' : 'tokens were'} revoked; create new ones for your scripts and CI.`}
        </p>
        {username && (
          <p data-testid="sign-in-as" className={v2 ? 'm-0 text-text-tertiary' : 'text-sm text-text-secondary'}>
            Sign in as <span className="font-medium text-text-primary">{username}</span> or with your e-mail.
          </p>
        )}
        <AuthLink to="/login">Sign in</AuthLink>
      </div>
    );
  }
  return (
    <form onSubmit={handleSubmit} className={v2 ? 'flex flex-col gap-4' : 'space-y-5'}>
      <AuthHeading title="Choose a new password" />
      {error && <AuthAlert>{error}</AuthAlert>}
      <NewPasswordFields id="new-password" label="New password" password={password} confirm={confirm}
        onPasswordChange={setPassword} onConfirmChange={setConfirm} disabled={loading || !token} />
      <AuthButton type="submit" disabled={loading || !token || !newPasswordReady(password, confirm)} busy={loading} label="Set password" />
    </form>
  );
}
