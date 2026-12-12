import { useEffect, useState } from 'react';
import { Link } from 'react-router-dom';
import { ChevronLeft, Loader2, ShieldCheck } from 'lucide-react';
import { Button } from '../components/Button';
import { useDocumentTitle } from '../hooks/useDocumentTitle';
import { confirmEnrollment, disableTwoStep, getTwoStepStatus, startEnrollment, type Enrollment, type SecondFactor } from '../api/studioMfa';
import { serverErrorMessage } from '../utils/serverError';
import { Section } from './usage/UsageParts';
import { DeleteAccountSection } from '../components/account/DeleteAccountSection';
import { ChangeEmailForm } from './account/ChangeEmailForm';
import { ChangePasswordForm } from './account/ChangePasswordForm';
import { UndoReview } from './account/UndoReview';

const FIELD_CLASS = 'w-full max-w-xs px-3 py-2 bg-bg-secondary border border-border-primary rounded-lg text-text-primary focus:outline-none focus:ring-2 focus:ring-purple-500';

// The enrolment's QR code. The library loads only when someone sets two-step up.
function QrCode({ uri }: { readonly uri: string }) {
  const [image, setImage] = useState<string | null>(null);
  useEffect(() => {
    let cancelled = false;
    import('qrcode')
      .then((qr) => qr.toDataURL(uri, { margin: 1, width: 192 }))
      .then((url) => { if (!cancelled) setImage(url); })
      .catch(() => { if (!cancelled) setImage(null); });
    return () => { cancelled = true; };
  }, [uri]);
  if (!image) return null;
  return <img src={image} alt="QR code for your authenticator app" width={192} height={192} className="rounded bg-white p-1" />;
}

function RecoveryCodes({ codes, onDone }: { readonly codes: readonly string[]; readonly onDone: () => void }) {
  return (
    <div className="space-y-3" data-testid="recovery-codes">
      <p className="text-text-secondary">
        Two-step sign-in is on. Keep these recovery codes somewhere safe: each works once if you lose your device, and they are not shown again.
      </p>
      <ul className="grid grid-cols-2 gap-1 font-mono text-sm max-w-xs">
        {codes.map((code) => <li key={code}>{code}</li>)}
      </ul>
      <div className="flex gap-2">
        <Button type="button" variant="secondary" onClick={() => void navigator.clipboard?.writeText(codes.join('\n'))}>Copy codes</Button>
        <Button type="button" onClick={onDone}>I saved them</Button>
      </div>
    </div>
  );
}

function Enroll({ onConfirmed }: { readonly onConfirmed: (codes: string[]) => void }) {
  const [enrollment, setEnrollment] = useState<Enrollment | null>(null);
  const [password, setPassword] = useState('');
  const [code, setCode] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const run = async (action: () => Promise<void>, fallback: string) => {
    setBusy(true);
    setError(null);
    try {
      await action();
    } catch (err) {
      setError(serverErrorMessage(err, fallback));
    } finally {
      setBusy(false);
    }
  };

  if (!enrollment) {
    return (
      <form
        className="space-y-2"
        onSubmit={(event) => { event.preventDefault(); void run(async () => setEnrollment(await startEnrollment(password)), 'Could not start set-up'); }}
      >
        <p className="text-text-secondary">Ask for a code from an authenticator app each time you sign in with your password or a provider.</p>
        <label className="block text-sm text-text-secondary">
          <span>Your password</span>
          <input type="password" autoComplete="current-password" className={`mt-1 block ${FIELD_CLASS}`} value={password} onChange={(event) => setPassword(event.target.value)} />
        </label>
        <p className="text-xs text-text-tertiary">Signed up with Google or GitHub and never set a password? Get one with the reset link under Password first.</p>
        <Button type="submit" disabled={busy || password === ''}>
          Set up two-step sign-in
        </Button>
        {error && <p role="alert" className="text-red-400">{error}</p>}
      </form>
    );
  }
  return (
    <form
      className="space-y-3"
      onSubmit={(event) => { event.preventDefault(); void run(async () => onConfirmed(await confirmEnrollment(password, code.trim())), 'That code was not accepted'); }}
    >
      <p className="text-text-secondary">Scan the QR code with your authenticator app, or type the key in by hand. Then enter the code it shows.</p>
      <QrCode uri={enrollment.otpauthUri} />
      <p>Key: <code data-testid="enroll-secret" className="font-mono break-all">{enrollment.secret}</code></p>
      <label className="block text-sm text-text-secondary">
        <span>Code from the app</span>
        <input className={`mt-1 block ${FIELD_CLASS}`} inputMode="numeric" autoComplete="one-time-code" value={code} onChange={(event) => setCode(event.target.value)} />
      </label>
      <Button type="submit" disabled={busy || code.trim() === ''}>
        {busy && <Loader2 className="w-4 h-4 animate-spin" aria-hidden="true" />} Turn on
      </Button>
      {error && <p role="alert" className="text-red-400">{error}</p>}
    </form>
  );
}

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

type View = { readonly kind: 'loading' } | { readonly kind: 'failed' } | { readonly kind: 'off' } | { readonly kind: 'on' } | { readonly kind: 'codes'; readonly codes: readonly string[] };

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

// The person's own sign-in security. Two-step is off by default; nothing forces anyone to turn it on.
export function AccountSecurityPage() {
  useDocumentTitle('Account security');
  const [view, setView] = useState<View>({ kind: 'loading' });
  const twoStepOn = twoStepKnown(view);
  useEffect(() => {
    let cancelled = false;
    getTwoStepStatus()
      .then((enabled) => { if (!cancelled) setView({ kind: enabled ? 'on' : 'off' }); })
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
        {view.kind === 'codes' && <RecoveryCodes codes={view.codes} onDone={() => setView({ kind: 'on' })} />}
        {view.kind === 'on' && <Disable onDisabled={() => setView({ kind: 'off' })} />}
      </Section>
      <DeleteAccountSection twoStepOn={view.kind === 'on' || view.kind === 'codes'} />
    </div>
  );
}
