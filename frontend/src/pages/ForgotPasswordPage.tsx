import { useState } from 'react';
import { api } from '../api/client';
import { AuthAlert, AuthButton, AuthHeading, AuthLink, useAuthInput, useAuthLabel } from '../components/auth/v2/AuthParts';
import { useAuthV2 } from '../components/auth/v2/AuthLook';
import { useDocumentTitle } from '../hooks/useDocumentTitle';

interface ResetSendResponse {
  expiresInMinutes?: number;
}

function sendFailure(err: unknown): string {
  const status = (err as { response?: { status?: number } }).response?.status;
  if (status === 429) return 'Too many reset requests. Wait a while and try again.';
  return 'Could not send the reset link. Try again later.';
}

// Asks for a reset link. The server answers the same for every address, so
// the page never says whether an account exists.
export function ForgotPasswordPage() {
  useDocumentTitle('Forgot password');
  const v2 = useAuthV2();
  const input = useAuthInput();
  const label = useAuthLabel();
  const [email, setEmail] = useState('');
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [sent, setSent] = useState<ResetSendResponse | null>(null);

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    const address = email.trim();
    if (!address) return;
    setError(null);
    setLoading(true);
    try {
      const { data } = await api.post<ResetSendResponse>('/email/reset/send', { email: address });
      setSent(data ?? {});
    } catch (err: unknown) {
      setError(sendFailure(err));
    } finally {
      setLoading(false);
    }
  };

  const backToSignIn = (
    <p className={v2 ? 'm-0 text-center text-text-tertiary' : 'text-center text-sm text-text-secondary'}>
      <AuthLink to="/login">Back to sign in</AuthLink>
    </p>
  );

  if (sent) {
    const minutes = sent.expiresInMinutes;
    return (
      <div className={v2 ? 'flex flex-col gap-4' : 'space-y-5'}>
        <AuthHeading title="Check your email" />
        <p data-testid="reset-link-sent" className={v2 ? 'm-0 text-text-tertiary' : 'text-sm text-text-secondary'}>
          If an account exists for that address, we've sent a link.
          {typeof minutes === 'number' && ` It expires in ${minutes} minutes.`}
        </p>
        {backToSignIn}
      </div>
    );
  }

  return (
    <form onSubmit={handleSubmit} className={v2 ? 'flex flex-col gap-4' : 'space-y-5'}>
      <AuthHeading title="Forgot password" subtitle="Enter your account's email and we'll send you a link to choose a new password." />
      {error && <AuthAlert>{error}</AuthAlert>}
      <div className={v2 ? 'flex flex-col gap-1.5' : undefined}>
        <label htmlFor="email" className={label}>Email</label>
        <input id="email" type="email" autoComplete="email" value={email}
          onChange={(e) => setEmail(e.target.value)} disabled={loading} placeholder="you@company.com" className={input} />
      </div>
      <AuthButton type="submit" disabled={loading || !email.trim()} busy={loading} label="Send reset link" />
      {backToSignIn}
    </form>
  );
}
