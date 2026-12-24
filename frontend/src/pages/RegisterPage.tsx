import { useState } from 'react';
import { useNavigate, useSearchParams } from 'react-router-dom';
import { useQueryClient } from '@tanstack/react-query';
import { useAuthStore } from '../stores/auth-store';
import { api } from '../api/client';
import { AuthAlert, AuthButton, AuthHeading, AuthLink, AUTH_INPUT, AUTH_LABEL } from '../components/auth/v2/AuthParts';
import { NewPasswordFields, newPasswordReady } from '../components/auth/NewPasswordFields';
import { ResendVerification } from '../components/auth/ResendVerification';
import { ProviderButtons } from '../components/auth/ProviderSignIn';
import { CreditTermsBox } from '../components/auth/CreditTermsBox';
import { LegalConsent } from '../components/auth/LegalConsent';
import { useCreditTerms } from '../hooks/useDeploymentMode';
import { useDocumentTitle } from '../hooks/useDocumentTitle';
import { USERNAME_RULE, usernameError } from '../utils/names';

// An invite link opened by someone who is signed in joins that account: no second one is offered.
export function RegisterPage() {
  const [searchParams] = useSearchParams();
  const inviteToken = searchParams.get('invite') ?? '';
  const email = useAuthStore((s) => s.user?.email);
  if (inviteToken && email !== undefined) return <SignedInInvite token={inviteToken} email={email} />;
  return <SignUpForm />;
}

function SignUpForm() {
  useDocumentTitle('Sign up');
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
  const [social, setSocial] = useState(false);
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
  const fieldGap = 'flex flex-col gap-1.5';
  if (pendingEmail) {
    return (
      <div data-testid="check-email" className="flex flex-col items-start gap-3">
        <MailIcon />
        <AuthHeading title="Check your email" step="Step 2 of 2"
          subtitle={<>We sent a link to <strong className="text-text-primary">{pendingEmail}</strong>. Open it to verify your address and finish setting up.</>} />
        <p className="m-0 text-[13px] text-text-tertiary">You can create projects after your email is verified.</p>
        <div className="w-full"><ResendVerification email={pendingEmail} /></div>
        <p className="m-0 text-[13px] text-text-tertiary">
          Wrong address? <AuthLink to="/register">Start again</AuthLink> ·{' '}
          <AuthLink to="/login">Back to sign in</AuthLink>
        </p>
      </div>
    );
  }

  return (
    <div className="flex flex-col gap-4">
      <AuthHeading title="Create your account" step="Step 1 of 2" />
      <p className="m-0 text-[13px] font-medium text-purple-400">You vibe, we care.</p>
      <p className="m-0 text-[13px] text-text-tertiary">Your idea, our infrastructure. Let&apos;s build.</p>

      {inviteToken && (
        <div data-testid="invite-banner" className="px-4 py-3 rounded-lg bg-purple-500/10 border border-purple-500/30 text-purple-300 text-sm">
          You have been invited to an organization. Create an account to join it, or sign in if you already have one.
        </div>
      )}

      <CreditTermsBox accepted={termsAccepted} onChange={setTermsAccepted} disabled={loading} />

      <ProviderButtons invite={inviteToken || undefined} creditTerms={acceptedTerms} note={<LegalConsent />} onShown={setSocial} />

      <form onSubmit={handleSubmit} className="flex flex-col gap-3.5">
        <div className="flex flex-col gap-4">
          <div className={fieldGap}>
            <label htmlFor="username" className={AUTH_LABEL}>Username</label>
            <input id="username" type="text" autoComplete="username" value={username} onChange={(e) => setUsername(e.target.value)}
              className={AUTH_INPUT} placeholder="johndoe" disabled={loading} onBlur={() => setUsernameTouched(true)} aria-invalid={usernameInvalid} aria-describedby="username-rule" />
            {usernameInvalid ? (
              <p id="username-rule" role="alert" className="mt-1 text-xs text-red-400" data-testid="username-error">{USERNAME_RULE}</p>
            ) : (
              <p id="username-rule" className="mt-1 text-xs text-text-tertiary">{USERNAME_RULE}</p>
            )}
          </div>
          <div className={fieldGap}>
            <label htmlFor="email" className={AUTH_LABEL}>Email</label>
            <input id="email" type="email" autoComplete="email" value={email} onChange={(e) => setEmail(e.target.value)}
              className={AUTH_INPUT} placeholder="you@company.com" disabled={loading} aria-describedby="mailnote" />
            <span id="mailnote" className="text-[13px] text-text-tertiary">Disposable or temporary email addresses are not accepted. Use an address you keep.</span>
          </div>
          <NewPasswordFields id="password" label="Password" password={password} confirm={confirm}
            onPasswordChange={setPassword} onConfirmChange={setConfirm} placeholder="Choose a password" disabled={loading} />
        </div>

        {error && <AuthAlert>{error}</AuthAlert>}

        <AuthButton type="submit" disabled={loading || !newPasswordReady(password, confirm)} busy={loading} label="Create account" busyLabel="Creating account..." />
        {/* Said once: under the provider buttons when there are any, else here. */}
        {!social && <LegalConsent />}
      </form>

      <p className="m-0 text-center text-text-tertiary">
        Already have an account? <AuthLink to={signInPath}>Sign in</AuthLink>
      </p>
    </div>
  );
}

function SignedInInvite({ token, email }: { readonly token: string; readonly email: string }) {
  useDocumentTitle('Invite');
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const { clearAuth, logout } = useAuthStore();
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const accept = async (e: React.FormEvent) => {
    e.preventDefault();
    setError(null);
    setBusy(true);
    try {
      const accepted = await api.post<{ orgId?: string }>('/orgs/invites/accept', { token });
      await queryClient.invalidateQueries();
      navigate('/orgs', { replace: true, state: { joinedOrgId: accepted.data?.orgId ?? '' } });
    } catch (err: unknown) {
      const axiosErr = err as { response?: { status?: number; data?: { error?: string } } };
      // The session had already ended: the sign-up form and its "Sign in" link still carry the invite.
      if (axiosErr.response?.status === 401) clearAuth();
      else setError(axiosErr.response?.data?.error || 'Could not accept the invite');
      setBusy(false);
    }
  };

  return (
    <form onSubmit={(e) => void accept(e)} className="flex flex-col gap-4">
      <AuthHeading title="Join the organization" />
      <p data-testid="invite-signed-in" className="m-0 text-sm text-text-secondary">
        You have been invited to an organization. You are signed in as <strong className="break-all text-text-primary">{email}</strong>.
      </p>
      {error && <AuthAlert>{error}</AuthAlert>}
      <AuthButton type="submit" disabled={busy} busy={busy} label="Accept invite" busyLabel="Joining..." />
      <p className="m-0 text-center text-[13px] text-text-tertiary">
        Invited at another address?{' '}
        <button type="button" className="text-purple-400 hover:underline" onClick={() => void logout()}>Sign out</button>
      </p>
    </form>
  );
}

function MailIcon() {
  return (
    <svg width="36" height="36" viewBox="0 0 24 24" fill="none" stroke="#b9a4ff" strokeWidth="1.8" aria-hidden="true"><rect x="3" y="5" width="18" height="14" rx="2" /><path d="M3 7l9 6 9-6" /></svg>
  );
}
