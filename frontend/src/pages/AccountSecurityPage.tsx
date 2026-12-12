import { useEffect, useState } from 'react';
import { Link } from 'react-router-dom';
import { ChevronLeft, Loader2, ShieldCheck } from 'lucide-react';
import { Button } from '../components/Button';
import { useDocumentTitle } from '../hooks/useDocumentTitle';
import { disableTwoStep, getTwoStepStatus, type SecondFactor } from '../api/studioMfa';
import { serverErrorMessage } from '../utils/serverError';
import { Section } from './usage/UsageParts';
import { DeleteAccountSection } from '../components/account/DeleteAccountSection';
import { ChangeEmailForm } from './account/ChangeEmailForm';
import { ChangePasswordForm } from './account/ChangePasswordForm';
import { UndoReview } from './account/UndoReview';
import { Enroll, FIELD_CLASS, RecoveryCodes } from '../components/account/TwoStepSetup';
import { RecoveryCodesSection } from '../components/account/RecoveryCodesSection';
import { SessionsSection } from '../components/account/SessionsSection';

function Disable({ onDisabled }: { readonly onDisabled: () => void }) {
  const [useRecovery, setUseRecovery] = useState(false);
  const [value, setValue] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const submit = async (event: React.FormEvent) => {
    event.preventDefault();
    const typed = value.trim();
    const factor: SecondFactor = useRecovery ? { recoveryCode: typed } : { code: typed };
    setBusy(true);
    setError(null);
    try {
      await disableTwoStep(factor);
      onDisabled();
    } catch (err) {
      setError(serverErrorMessage(err, 'Could not turn off two-step sign-in'));
      setBusy(false);
    }
  };
  return (
    <form className="space-y-3" onSubmit={(event) => void submit(event)}>
      <p className="text-text-secondary">Two-step sign-in is on. To turn it off, enter a current code or a recovery code.</p>
      <label className="block text-sm text-text-secondary">
        <span>{useRecovery ? 'Recovery code' : 'Code from the app'}</span>
        <input className={`mt-1 block ${FIELD_CLASS}`} autoComplete="one-time-code" value={value} onChange={(event) => setValue(event.target.value)} />
      </label>
      <div className="flex items-center gap-3">
        <Button type="submit" variant="danger" disabled={busy || value.trim() === ''}>Turn off</Button>
        <button type="button" className="text-sm text-purple-400" onClick={() => { setUseRecovery(!useRecovery); setValue(''); setError(null); }}>
          {useRecovery ? 'Use the app instead' : 'Use a recovery code'}
        </button>
      </div>
      {error && <p role="alert" className="text-red-400">{error}</p>}
    </form>
  );
}

type View =
  | { readonly kind: 'loading' }
  | { readonly kind: 'failed' }
  | { readonly kind: 'off' }
  | { readonly kind: 'on'; readonly codesLeft: number }
  | { readonly kind: 'codes'; readonly codes: readonly string[] };

// Whether two-step is on, once known: the password and address forms ask for a code only then.
function twoStepKnown(view: View): boolean | null {
  if (view.kind === 'off') return false;
  if (view.kind === 'on' || view.kind === 'codes') return true;
  return null;
}

// The password and the address, changed with the same forms as the Account page (EXC-988), which
// sits behind studio_v2; this page is in every Studio.
function Credentials({ twoStepOn }: { readonly twoStepOn: boolean }) {
  return (
    <>
      <Section title="Password">
        <ChangePasswordForm twoStepOn={twoStepOn} />
        <p className="text-text-secondary">
          Forgot it, or never set one? <Link to="/forgot-password" className="text-purple-400 hover:underline">Get a reset link</Link> by email.
        </p>
      </Section>
      <Section title="Email address">
        <ChangeEmailForm twoStepOn={twoStepOn} />
      </Section>
    </>
  );
}

// The person's own sign-in security: two-step sign-in (off by default for customers; platform staff
// are held at its set-up), recovery codes and the browser sessions signed in to the account.
export function AccountSecurityPage() {
  useDocumentTitle('Account security');
  const [view, setView] = useState<View>({ kind: 'loading' });
  const twoStepOn = twoStepKnown(view);
  useEffect(() => {
    let cancelled = false;
    getTwoStepStatus()
      .then((status) => { if (!cancelled) setView(status.enabled ? { kind: 'on', codesLeft: status.recoveryCodesLeft ?? 0 } : { kind: 'off' }); })
      .catch(() => { if (!cancelled) setView({ kind: 'failed' }); });
    return () => { cancelled = true; };
  }, []);

  return (
    <div className="mx-auto max-w-3xl space-y-4" data-testid="account-security-page">
      <Link to="/" className="inline-flex items-center gap-1 text-sm text-text-secondary hover:text-text-primary">
        <ChevronLeft className="h-4 w-4" aria-hidden="true" />Back
      </Link>
      <h1 className="flex items-center gap-2 text-xl font-semibold text-text-primary"><ShieldCheck className="w-5 h-5" aria-hidden="true" /> Account security</h1>
      <UndoReview />
      {twoStepOn !== null && <Credentials twoStepOn={twoStepOn} />}
      <Section title="Two-step sign-in">
        {view.kind === 'loading' && <Loader2 className="w-4 h-4 animate-spin" aria-label="Loading" />}
        {view.kind === 'failed' && <p role="alert" className="text-red-400">Could not read your two-step sign-in status.</p>}
        {view.kind === 'off' && <Enroll onConfirmed={(codes) => setView({ kind: 'codes', codes })} />}
        {view.kind === 'codes' && <RecoveryCodes codes={view.codes} onDone={() => setView({ kind: 'on', codesLeft: view.codes.length })} />}
        {view.kind === 'on' && <Disable onDisabled={() => setView({ kind: 'off' })} />}
      </Section>
      {view.kind === 'on' && (
        <Section title="Recovery codes">
          <RecoveryCodesSection left={view.codesLeft} />
        </Section>
      )}
      <Section title="Where you're signed in">
        <SessionsSection />
      </Section>
      <DeleteAccountSection twoStepOn={view.kind === 'on' || view.kind === 'codes'} />
    </div>
  );
}
