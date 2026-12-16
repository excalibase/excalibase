import { useState } from 'react';
import { Button } from '../../components/Button';
import { disableTwoStep, type SecondFactor } from '../../api/studioMfa';
import { serverErrorMessage } from '../../utils/serverError';
import { FIELD_CLASS } from '../../components/account/TwoStepSetup';

export function DisableTwoStep({ onDisabled }: { readonly onDisabled: () => void }) {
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
      {error && <p role="alert" className="text-bad-text">{error}</p>}
    </form>
  );
}
