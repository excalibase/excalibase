import { useState } from 'react';
import { Loader2 } from 'lucide-react';
import { Button } from '../Button';
import { regenerateRecoveryCodes } from '../../api/studioMfa';
import { serverErrorMessage } from '../../utils/serverError';
import { FIELD_CLASS, RecoveryCodes } from './TwoStepSetup';

// Below this many codes left the count asks for new ones.
const FEW_CODES_LEFT = 3;

function codesLeftText(left: number): string {
  return `${left} recovery code${left === 1 ? '' : 's'} left`;
}

function RegenerateForm({ onCodes, onCancel }: { readonly onCodes: (codes: string[]) => void; readonly onCancel: () => void }) {
  const [password, setPassword] = useState('');
  const [code, setCode] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const submit = async (event: React.FormEvent) => {
    event.preventDefault();
    setBusy(true);
    setError(null);
    try {
      onCodes(await regenerateRecoveryCodes(password, code.trim()));
    } catch (err) {
      setError(serverErrorMessage(err, 'Could not regenerate your recovery codes'));
      setBusy(false);
    }
  };
  return (
    <form className="space-y-2" onSubmit={(event) => void submit(event)}>
      <p className="text-text-secondary">Every old recovery code stops working, and the new ones are shown once.</p>
      <label className="block text-sm text-text-secondary">
        <span>Your password</span>
        <input type="password" autoComplete="current-password" className={`mt-1 block ${FIELD_CLASS}`} value={password} onChange={(event) => setPassword(event.target.value)} />
      </label>
      <label className="block text-sm text-text-secondary">
        <span>Code from the app</span>
        <input className={`mt-1 block ${FIELD_CLASS}`} inputMode="numeric" autoComplete="one-time-code" value={code} onChange={(event) => setCode(event.target.value)} />
      </label>
      <div className="flex gap-2">
        <Button type="submit" disabled={busy || password === '' || code.trim() === ''}>
          {busy && <Loader2 className="w-4 h-4 animate-spin" aria-hidden="true" />} Replace my recovery codes
        </Button>
        <Button type="button" variant="secondary" onClick={onCancel}>Cancel</Button>
      </div>
      {error && <p role="alert" className="text-bad-text">{error}</p>}
    </form>
  );
}

type Stage = { readonly kind: 'count' } | { readonly kind: 'form' } | { readonly kind: 'codes'; readonly codes: readonly string[] };

// How many recovery codes are left, and a way to replace them all (EXC-990).
export function RecoveryCodesSection({ left }: { readonly left: number }) {
  // The count the server gave, until a regeneration here replaces it.
  const [regenerated, setRegenerated] = useState<number | null>(null);
  const codesLeft = regenerated ?? left;
  const [stage, setStage] = useState<Stage>({ kind: 'count' });

  if (stage.kind === 'codes') {
    return (
      <RecoveryCodes
        codes={stage.codes}
        intro="Your old codes no longer work."
        onDone={() => { setRegenerated(stage.codes.length); setStage({ kind: 'count' }); }}
      />
    );
  }
  return (
    <div className="space-y-3">
      <p data-testid="recovery-codes-left" className={codesLeft < FEW_CODES_LEFT ? 'text-warn-text' : 'text-text-secondary'}>
        {codesLeftText(codesLeft)}.{codesLeft < FEW_CODES_LEFT && ' Regenerate them before you run out.'}
      </p>
      {stage.kind === 'form'
        ? <RegenerateForm onCodes={(codes) => setStage({ kind: 'codes', codes })} onCancel={() => setStage({ kind: 'count' })} />
        : <Button type="button" variant="secondary" onClick={() => setStage({ kind: 'form' })}>Regenerate recovery codes</Button>}
    </div>
  );
}
