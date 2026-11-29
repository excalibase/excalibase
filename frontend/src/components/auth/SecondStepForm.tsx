import { useState } from 'react';
import { Loader2 } from 'lucide-react';
import { Button } from '../Button';
import { completeSignIn, type SecondFactor } from '../../api/studioMfa';
import type { AuthUser } from '../../stores/auth-store';
import { serverErrorMessage } from '../../utils/serverError';

interface SecondStepFormProps {
  // The interim token from the password step; empty after a provider sign-in, where a cookie holds it.
  readonly mfaToken: string;
  readonly onSignedIn: (user: AuthUser) => void | Promise<void>;
}

const FIELD_CLASS =
  'w-full px-3 py-2.5 bg-bg-secondary border border-border-primary rounded-lg text-text-primary focus:outline-none focus:ring-2 focus:ring-purple-500 focus:border-transparent transition-colors';

// The second sign-in step: a code from the authenticator app, or a recovery code when the device is gone.
export function SecondStepForm({ mfaToken, onSignedIn }: SecondStepFormProps) {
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
    <form onSubmit={(event) => void submit(event)} className="space-y-5" data-testid="second-step">
      <div>
        <h2 className="text-lg font-semibold text-text-primary mb-1">Two-step sign-in</h2>
        <p className="text-sm text-text-secondary">
          {useRecovery ? 'Enter one of your recovery codes. Each works once.' : 'Enter the 6-digit code from your authenticator app.'}
        </p>
      </div>
      {error && <div role="alert" className="px-4 py-3 rounded-lg bg-red-500/10 border border-red-500/30 text-red-400 text-sm">{error}</div>}
      <div>
        <label htmlFor="second-step-code" className="block text-sm font-medium text-text-secondary mb-1.5">
          {useRecovery ? 'Recovery code' : 'Code'}
        </label>
        <input
          id="second-step-code"
          type="text"
          inputMode={useRecovery ? 'text' : 'numeric'}
          autoComplete="one-time-code"
          value={value}
          onChange={(event) => setValue(event.target.value)}
          className={FIELD_CLASS}
          disabled={busy}
        />
      </div>
      <Button type="submit" disabled={busy} className="w-full flex items-center justify-center gap-2">
        {busy && <Loader2 className="w-4 h-4 animate-spin" aria-hidden="true" />}
        {busy ? 'Checking...' : 'Verify'}
      </Button>
      <button
        type="button"
        className="text-sm text-purple-400 hover:text-purple-300"
        onClick={() => { setUseRecovery(!useRecovery); setValue(''); setError(null); }}
      >
        {useRecovery ? 'Use the authenticator app instead' : 'Use a recovery code'}
      </button>
    </form>
  );
}
