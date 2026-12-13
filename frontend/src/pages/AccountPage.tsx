import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { KeyRound, Loader2, ShieldCheck } from 'lucide-react';
import { mailFailure, sendPasswordReset, sendVerificationEmail, useMe } from '../api/account';
import { getTwoStepStatus } from '../api/studioMfa';
import { Button } from '../components/Button';
import { useDocumentTitle } from '../hooks/useDocumentTitle';
import { useAuthStore } from '../stores/auth-store';
import { Line, Section } from './usage/UsageParts';
import { ChangeEmailForm } from './account/ChangeEmailForm';
import { ChangePasswordForm } from './account/ChangePasswordForm';

interface MailAction {
  readonly run: () => Promise<string>;
  readonly failure: string;
}

// One button that sends a mail and then says what happened; failures stay on screen as an alert.
function MailButton({ label, action }: { readonly label: string; readonly action: MailAction }) {
  const [busy, setBusy] = useState(false);
  const [done, setDone] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const click = async () => {
    setBusy(true);
    setError(null);
    try {
      setDone(await action.run());
    } catch (err) {
      setDone(null);
      setError(mailFailure(err, action.failure));
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="space-y-2">
      <Button type="button" onClick={click} disabled={busy}>
        {busy && <Loader2 className="w-4 h-4 animate-spin" aria-hidden="true" />} {label}
      </Button>
      {done && <output className="block text-text-secondary">{done}</output>}
      {error && <p role="alert" className="text-red-400">{error}</p>}
    </div>
  );
}

const verifyAction: MailAction = {
  failure: 'Could not send the verification email. Try again later.',
  run: async () => {
    await sendVerificationEmail();
    return 'The verification email is on its way.';
  },
};

const resetAction = (email: string): MailAction => ({
  failure: 'Could not send the reset link. Try again later.',
  run: async () => {
    const { expiresInMinutes } = await sendPasswordReset(email);
    const expiry = typeof expiresInMinutes === 'number' ? ` It expires in ${expiresInMinutes} minutes.` : '';
    return `If the address can receive mail, a reset link is on its way.${expiry}`;
  },
});

function verification(verifiedAt: string | undefined, known: boolean): string | null {
  if (!known) return null;
  return verifiedAt ? 'Verified' : 'Not verified';
}

// The person's own account (studio_v2). The password and the address change here after the password
// is typed again (EXC-988); the emailed reset link stays for a forgotten password or an account with none.
export function AccountPage() {
  useDocumentTitle('Account');
  const stored = useAuthStore((s) => s.user);
  const me = useMe();
  // Read afresh on every visit: a status cached before two-step was turned on or off would show the wrong field.
  const twoStep = useQuery({ queryKey: ['studio-mfa'], queryFn: getTwoStepStatus, staleTime: 0, refetchOnMount: 'always' });
  const twoStepOn = twoStep.data?.enabled === true;
  const twoStepRead = twoStep.isSuccess && twoStep.isFetchedAfterMount && !twoStep.isFetching;
  const profile = me.data ?? stored;
  const status = verification(me.data?.emailVerifiedAt, me.data !== undefined);
  return (
    <div className="mx-auto max-w-3xl space-y-4" data-testid="account-page">
      <h1 className="text-xl font-semibold text-text-primary">Account</h1>
      {profile && (
        <Section title="Profile">
          <Line label="Username" value={profile.username} />
          <Line label="Email" value={profile.email} />
          {status && <Line label="Email status" value={status} />}
          <Line label="Role" value={profile.role} />
          {status === 'Not verified' && <MailButton label="Send verification email" action={verifyAction} />}
        </Section>
      )}
      {profile && (
        <Section title="Password">
          {twoStepRead && <ChangePasswordForm twoStepOn={twoStepOn} />}
          {twoStep.isError && <p role="alert" className="text-red-400">Could not load your sign-in settings, so the password and address cannot be changed here right now.</p>}
          <p className="text-text-secondary">Forgot it, or never set one? We email a link to {profile.email}.</p>
          <MailButton label="Email me a reset link" action={resetAction(profile.email)} />
        </Section>
      )}
      {profile && twoStepRead && (
        <Section title="Email address">
          <ChangeEmailForm twoStepOn={twoStepOn} />
        </Section>
      )}
      <Section title="Two-step sign-in">
        <p className="text-text-secondary">Ask for a code from an authenticator app when you sign in. Off unless you turn it on.</p>
        <Link to="/account/security" className="inline-flex items-center gap-2 text-purple-400 hover:underline">
          <ShieldCheck className="w-4 h-4" aria-hidden="true" /> Account security
        </Link>
      </Section>
      <Section title="Access keys">
        <p className="text-text-secondary">Keys for the CLI, CI and coding tools. Each acts with your own role.</p>
        <Link to="/account/tokens" className="inline-flex items-center gap-2 text-purple-400 hover:underline">
          <KeyRound className="w-4 h-4" aria-hidden="true" /> Manage access keys
        </Link>
      </Section>
    </div>
  );
}
