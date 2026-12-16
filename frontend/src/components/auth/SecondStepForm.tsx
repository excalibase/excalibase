import { useState } from 'react';
import { AuthAlert, AuthButton, AuthHeading, useAuthInput, useAuthLabel } from './v2/AuthParts';
import { useAuthV2 } from './v2/AuthLook';
import { completeSignIn, type SecondFactor, type SignedIn } from '../../api/studioMfa';
import { serverErrorMessage } from '../../utils/serverError';

interface SecondStepFormProps {
  // The interim token from the password step; empty after a provider sign-in, where a cookie holds it.
  readonly mfaToken: string;
  readonly onSignedIn: (signedIn: SignedIn) => void | Promise<void>;
}

// The second sign-in step: a code from the authenticator app, or a recovery code when the device is gone.
export function SecondStepForm({ mfaToken, onSignedIn }: SecondStepFormProps) {
  const v2 = useAuthV2();
  const input = useAuthInput();
  const label = useAuthLabel();
  const [useRecovery, setUseRecovery] = useState(false);
  const [value, setValue] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const submit = async (event: React.FormEvent) => {
    event.preventDefault();
    const typed = value.trim();
    if (!typed) {
      setError(useRecovery ? 'Enter a recovery code' : 'Enter the 6-digit code');
      return;
    }
    const factor: SecondFactor = useRecovery ? { recoveryCode: typed } : { code: typed };
    setBusy(true);
    setError(null);
    try {
      await onSignedIn(await completeSignIn(mfaToken, factor));
    } catch (err) {
      setError(serverErrorMessage(err, 'Sign-in failed. Please try again.'));
      setBusy(false);
    }
  };

  return (
    <form onSubmit={(event) => void submit(event)} className={v2 ? 'flex flex-col gap-4' : 'space-y-5'} data-testid="second-step">
      <AuthHeading title="Two-step sign-in"
        subtitle={useRecovery ? 'Enter one of your recovery codes. Each works once.' : 'Enter the 6-digit code from your authenticator app.'} />
      {error && <AuthAlert>{error}</AuthAlert>}
      <div className={v2 ? 'flex flex-col gap-1.5' : undefined}>
        <label htmlFor="second-step-code" className={label}>{useRecovery ? 'Recovery code' : 'Code'}</label>
        <input id="second-step-code" type="text" inputMode={useRecovery ? 'text' : 'numeric'} autoComplete="one-time-code"
          value={value} onChange={(event) => setValue(event.target.value)} className={input} disabled={busy} />
      </div>
      <AuthButton type="submit" disabled={busy} busy={busy} label="Verify" busyLabel="Checking..." />
      <button type="button" className="text-left text-sm text-purple-400 hover:text-purple-300"
        onClick={() => { setUseRecovery(!useRecovery); setValue(''); setError(null); }}>
        {useRecovery ? 'Use the authenticator app instead' : 'Use a recovery code'}
      </button>
    </form>
  );
}
