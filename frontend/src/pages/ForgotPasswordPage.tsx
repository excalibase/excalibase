import { useState } from 'react';
import { api } from '../api/client';
import { AuthAlert, AuthButton, AuthHeading, AuthLink, AUTH_INPUT, AUTH_LABEL } from '../components/auth/v2/AuthParts';
import { useDocumentTitle } from '../hooks/useDocumentTitle';
import { serverErrorMessage, serverErrorStatus } from '../utils/serverError';

interface ResetSendResponse {
  expiresInMinutes?: number;
}

function sendFailure(err: unknown): string {
  if (serverErrorStatus(err) === 429) return 'Too many reset requests. Wait a while and try again.';
  return serverErrorMessage(err, 'Could not send the reset link. Try again later.');
}

// Asks for a reset link. The server answers the same for every address, so
// the page never says whether an account exists.
export function ForgotPasswordPage() {
  useDocumentTitle('Forgot password');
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
    <p className="m-0 text-center text-text-tertiary">
      <AuthLink to="/login">Back to sign in</AuthLink>
    </p>
  );

  if (sent) {
    const minutes = sent.expiresInMinutes;
    return (
      <div className="flex flex-col gap-4">
        <AuthHeading title="Check your email" />
        <p data-testid="reset-link-sent" className="m-0 text-text-tertiary">
          If an account exists for that address, we've sent a link.
          {typeof minutes === 'number' && ` It expires in ${minutes} minutes.`}
        </p>
        {backToSignIn}
      </div>
    );
  }

  return (
    <form onSubmit={handleSubmit} className="flex flex-col gap-4">
      <AuthHeading title="Forgot password" subtitle="Enter your account's email and we'll send you a link to choose a new password." />
      {error && <AuthAlert>{error}</AuthAlert>}
      <div className="flex flex-col gap-1.5">
        <label htmlFor="email" className={AUTH_LABEL}>Email</label>
        <input id="email" type="email" autoComplete="email" value={email}
          onChange={(e) => setEmail(e.target.value)} disabled={loading} placeholder="you@company.com" className={AUTH_INPUT} />
      </div>
      <AuthButton type="submit" disabled={loading || !email.trim()} busy={loading} label="Send reset link" />
      {backToSignIn}
    </form>
  );
}
