import { useEffect, useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import { Loader2 } from 'lucide-react';
import { api } from '../api/client';
import { AuthAlert, AuthHeading, AuthLink } from '../components/auth/v2/AuthParts';
import { ResendVerification } from '../components/auth/ResendVerification';

type VerifyState = { kind: 'checking' } | { kind: 'verified' } | { kind: 'failed'; message: string };

export function VerifyEmailPage() {
  const [searchParams] = useSearchParams();
  const token = searchParams.get('token') ?? '';
  const [state, setState] = useState<VerifyState>(
    token ? { kind: 'checking' } : { kind: 'failed', message: 'This verification link is incomplete.' },
  );

  useEffect(() => {
    if (!token) return;
    let cancelled = false;
    api.post('/email/verify/confirm', { token })
      .then(() => { if (!cancelled) setState({ kind: 'verified' }); })
      .catch((err: unknown) => {
        const axiosErr = err as { response?: { data?: { error?: string } } };
        if (!cancelled) setState({ kind: 'failed', message: axiosErr.response?.data?.error || 'Could not verify your email.' });
      });
    return () => { cancelled = true; };
  }, [token]);

  if (state.kind === 'checking') {
    return (
      <div className="flex items-center gap-2 text-text-secondary text-sm">
        <Loader2 className="w-4 h-4 animate-spin" /> Verifying your email…
      </div>
    );
  }
  if (state.kind === 'verified') {
    return (
      <div data-testid="email-verified" className="flex flex-col gap-4">
        <AuthHeading title="Email verified" subtitle="Your account is ready." />
        <AuthLink to="/login">Sign in</AuthLink>
      </div>
    );
  }
  return (
    <div className="flex flex-col gap-4">
      <AuthHeading title="Could not verify your email" />
      <AuthAlert>{state.message}</AuthAlert>
      <ResendVerification />
    </div>
  );
}
