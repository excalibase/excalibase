import { useEffect, useState } from 'react';
import { Loader2 } from 'lucide-react';
import { Button } from '../Button';
import { confirmEnrollment, startEnrollment, type Enrollment } from '../../api/studioMfa';
import { serverErrorMessage } from '../../utils/serverError';

export const FIELD_CLASS = 'w-full max-w-xs px-3 py-2 bg-bg-secondary border border-border-primary rounded-lg text-text-primary focus:outline-none focus:ring-2 focus:ring-purple-500';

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

const NEW_CODES_INTRO = 'Two-step sign-in is on.';

// The recovery codes, shown once: after set-up, or after they are regenerated.
export function RecoveryCodes({ codes, onDone, intro = NEW_CODES_INTRO }: { readonly codes: readonly string[]; readonly onDone: () => void; readonly intro?: string }) {
  return (
    <div className="space-y-3" data-testid="recovery-codes">
      <p className="text-text-secondary">
        {intro} Keep these recovery codes somewhere safe: each works once if you lose your device, and they are not shown again.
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

// Set-up: the password, then the QR code and a first code from the app.
export function Enroll({ onConfirmed, onConfirming }: { readonly onConfirmed: (codes: string[]) => void; readonly onConfirming?: (inFlight: boolean) => void }) {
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
        <p className="text-xs text-text-tertiary">Signed up with Google or GitHub and never set a password? Use "Email me a reset link" on the Account page first.</p>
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
      onSubmit={(event) => {
        event.preventDefault();
        onConfirming?.(true);
        void run(async () => {
          try {
            onConfirmed(await confirmEnrollment(password, code.trim()));
          } catch (err) {
            onConfirming?.(false);
            throw err;
          }
        }, 'That code was not accepted');
      }}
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
