import { useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import { api } from '../api/client';
import { AuthAlert, AuthButton, AuthHeading, AuthLink, useAuthInput, useAuthLabel } from '../components/auth/v2/AuthParts';
import { useAuthV2 } from '../components/auth/v2/AuthLook';
import { NewPasswordFields, newPasswordReady } from '../components/auth/NewPasswordFields';
import { ResendVerification } from '../components/auth/ResendVerification';
import { ProviderButtons } from '../components/auth/ProviderSignIn';
import { CreditTermsBox } from '../components/auth/CreditTermsBox';
import { useCreditTerms } from '../hooks/useDeploymentMode';
import { useDocumentTitle } from '../hooks/useDocumentTitle';
import { USERNAME_RULE, usernameError } from '../utils/names';

export function RegisterPage() {
  useDocumentTitle('Sign up');
  const v2 = useAuthV2();
  const input = useAuthInput();
  const label = useAuthLabel();
  const [searchParams] = useSearchParams();
  const inviteToken = searchParams.get('invite') ?? '';

  const [username, setUsername] = useState('');
  const [email, setEmail] = useState('');
  const [password, setPassword] = useState('');
  const [confirm, setConfirm] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(false);
  const creditTerms = useCreditTerms();
  const [termsAccepted, setTermsAccepted] = useState(false);
  const acceptedTerms = creditTerms && termsAccepted ? creditTerms.termsVersion : undefined;
  const [pendingEmail, setPendingEmail] = useState<string | null>(null);
  const [usernameTouched, setUsernameTouched] = useState(false);
  const usernameInvalid = usernameTouched && usernameError(username.trim()) !== undefined;

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    setError(null);

    if (!newPasswordReady(password, confirm)) return;
    if (!username.trim() || !email.trim()) {
      setError('All fields are required');
      return;
    }
    setUsernameTouched(true);
    if (usernameError(username.trim())) return;

    setLoading(true);
    try {
      const response = await api.post<{ status: string; email: string }>('/auth/register', {
        username: username.trim(),
        email: email.trim(),
        password,
        ...(inviteToken ? { inviteToken } : {}),
        ...(acceptedTerms ? { creditTermsVersion: acceptedTerms } : {}),
      });
      setPendingEmail(response.data.email || email.trim());
    } catch (err: unknown) {
      const axiosErr = err as { response?: { status?: number; data?: { error?: string } } };
      if (axiosErr.response?.status === 409) {
        setError(axiosErr.response?.data?.error || 'Account already exists');
      } else {
        setError(axiosErr.response?.data?.error || 'Registration failed');
      }
    } finally {
      setLoading(false);
    }
  };

  const signInPath = inviteToken ? `/login?invite=${encodeURIComponent(inviteToken)}` : '/login';
  const fieldGap = v2 ? 'flex flex-col gap-1.5' : undefined;
  if (pendingEmail) {
    return (
      <div data-testid="check-email" className={v2 ? 'flex flex-col items-start gap-3' : 'space-y-4'}>
        {v2 && <MailIcon />}
        <AuthHeading title="Check your email" step={v2 ? 'Step 2 of 2' : undefined}
          subtitle={<>We sent a link to <strong className="text-text-primary">{pendingEmail}</strong>. Open it to {v2 ? 'verify your address and finish setting up' : 'finish creating your account, then sign in'}.</>} />
        {v2 && <p className="m-0 text-[13px] text-text-tertiary">You can create projects after your email is verified.</p>}
        <div className="w-full"><ResendVerification email={pendingEmail} /></div>
        <p className={v2 ? 'm-0 text-[13px] text-text-tertiary' : 'w-full text-center text-sm text-text-secondary'}>
          {v2 && <>Wrong address? <AuthLink to="/register">Start again</AuthLink> · </>}
          <AuthLink to="/login">Back to sign in</AuthLink>
        </p>
      </div>
    );
  }

  return (
    <div className={v2 ? 'flex flex-col gap-4' : undefined}>
      <AuthHeading title={v2 ? 'Create your account' : 'Create Account'} step={v2 ? 'Step 1 of 2' : undefined}
        subtitle={v2 ? undefined : 'Sign up to get started with Excalibase'} />

      {inviteToken && (
        <div data-testid="invite-banner" className="px-4 py-3 rounded-lg bg-purple-500/10 border border-purple-500/30 text-purple-300 text-sm">
          You have been invited to an organization. Create an account to join it, or sign in if you already have one.
        </div>
      )}

      {v2 && <CreditTermsBox accepted={termsAccepted} onChange={setTermsAccepted} disabled={loading} />}

      {v2 && <ProviderButtons invite={inviteToken || undefined} creditTerms={acceptedTerms} />}

      <form onSubmit={handleSubmit} className={v2 ? 'flex flex-col gap-3.5' : 'space-y-5'}>
        <div className={v2 ? 'flex flex-col gap-4' : 'space-y-4'}>
          <div className={fieldGap}>
            <label htmlFor="username" className={label}>Username</label>
            <input id="username" type="text" autoComplete="username" value={username} onChange={(e) => setUsername(e.target.value)}
              className={input} placeholder="johndoe" disabled={loading} onBlur={() => setUsernameTouched(true)} aria-invalid={usernameInvalid} aria-describedby="username-rule" />
            {usernameInvalid ? (
              <p id="username-rule" role="alert" className="mt-1 text-xs text-red-400" data-testid="username-error">{USERNAME_RULE}</p>
            ) : (
              <p id="username-rule" className="mt-1 text-xs text-text-tertiary">{USERNAME_RULE}</p>
            )}
          </div>
          <div className={fieldGap}>
            <label htmlFor="email" className={label}>Email</label>
            <input id="email" type="email" autoComplete="email" value={email} onChange={(e) => setEmail(e.target.value)}
              className={input} placeholder="you@company.com" disabled={loading} aria-describedby={v2 ? 'mailnote' : undefined} />
            {v2 && <span id="mailnote" className="text-[13px] text-text-tertiary">Disposable or temporary email addresses are not accepted. Use an address you keep.</span>}
          </div>
          <NewPasswordFields id="password" label="Password" password={password} confirm={confirm}
            onPasswordChange={setPassword} onConfirmChange={setConfirm} placeholder="Choose a password" disabled={loading} />
        </div>

        {!v2 && <CreditTermsBox accepted={termsAccepted} onChange={setTermsAccepted} disabled={loading} />}

        {error && <AuthAlert>{error}</AuthAlert>}

        <AuthButton type="submit" disabled={loading || !newPasswordReady(password, confirm)} busy={loading} label="Create account" busyLabel="Creating account..." />
      </form>

      {!v2 && <ProviderButtons invite={inviteToken || undefined} creditTerms={acceptedTerms} />}

      <p className={v2 ? 'm-0 text-center text-text-tertiary' : 'text-center text-sm text-text-secondary'}>
        Already have an account? <AuthLink to={signInPath}>Sign in</AuthLink>
      </p>
    </div>
  );
}

function MailIcon() {
  return (
    <svg width="36" height="36" viewBox="0 0 24 24" fill="none" stroke="#b9a4ff" strokeWidth="1.8" aria-hidden="true"><rect x="3" y="5" width="18" height="14" rx="2" /><path d="M3 7l9 6 9-6" /></svg>
  );
}
