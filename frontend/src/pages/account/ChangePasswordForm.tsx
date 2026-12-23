import { useState, type FormEvent } from 'react';
import { Loader2 } from 'lucide-react';
import { changePassword } from '../../api/account';
import { Button } from '../../components/Button';
import { serverErrorCode, serverErrorMessage } from '../../utils/serverError';
import { CodeField, Field } from './fields';
import { countOf } from '../../utils/plural';

const NO_PASSWORD = 'This account has no password yet (you sign in with Google or GitHub). Set one with the emailed reset link below.';

function mismatch(next: string, again: string): string | null {
  return next !== again ? 'The new passwords do not match.' : null;
}

// Changes the password in place: the current one again, and a code when two-step sign-in is on.
// Every other session ends; this browser gets a fresh one.
export function ChangePasswordForm({ twoStepOn }: { readonly twoStepOn: boolean }) {
  const [current, setCurrent] = useState('');
  const [next, setNext] = useState('');
  const [again, setAgain] = useState('');
  const [code, setCode] = useState('');
  const [revokeKeys, setRevokeKeys] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [done, setDone] = useState<string | null>(null);

  const submit = async (event: FormEvent) => {
    event.preventDefault();
    setDone(null);
    const problem = mismatch(next, again);
    setError(problem);
    if (problem) return;
    setBusy(true);
    try {
      const { accessTokensRevoked } = await changePassword({ currentPassword: current, newPassword: next, revokeAccessKeys: revokeKeys, ...(twoStepOn ? { code } : {}) });
      const keys = accessTokensRevoked > 0 ? ` ${countOf(accessTokensRevoked, 'access key was', 'access keys were')} revoked.` : '';
      setDone(`Password changed. Every other session was signed out.${keys}`);
      setCurrent('');
      setNext('');
      setAgain('');
      setCode('');
    } catch (err) {
      setError(serverErrorCode(err) === 'use_reset_link' ? NO_PASSWORD : serverErrorMessage(err, 'Could not change the password'));
    } finally {
      setBusy(false);
    }
  };

  return (
    <form className="space-y-3" onSubmit={submit} aria-label="Change password">
      <Field label="Current password" type="password" autoComplete="current-password" value={current} onChange={setCurrent} />
      <Field label="New password" type="password" autoComplete="new-password" value={next} onChange={setNext} />
      <Field label="New password again" type="password" autoComplete="new-password" value={again} onChange={setAgain} />
      {twoStepOn && <CodeField value={code} onChange={setCode} />}
      <label className="flex items-center gap-2 text-sm text-text-secondary">
        <input type="checkbox" checked={revokeKeys} onChange={(event) => setRevokeKeys(event.target.checked)} />
        Also revoke my access keys
      </label>
      <Button type="submit" disabled={busy || !current || !next}>
        {busy && <Loader2 className="w-4 h-4 animate-spin" aria-hidden="true" />} Change password
      </Button>
      {done && <output className="block text-text-secondary">{done}</output>}
      {error && <p role="alert" className="text-bad-text">{error}</p>}
    </form>
  );
}
