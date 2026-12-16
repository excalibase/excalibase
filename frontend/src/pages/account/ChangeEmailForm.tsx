import { useState, type FormEvent } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { Loader2 } from 'lucide-react';
import { cancelEmailChange, requestEmailChange, useEmailChange } from '../../api/account';
import { Button } from '../../components/Button';
import { serverErrorCode, serverErrorMessage } from '../../utils/serverError';
import { CodeField, Field } from './fields';

const NO_PASSWORD = 'This account has no password yet. Set one with the emailed reset link first, then change the address.';

function Pending({ newEmail, onCancelled }: { readonly newEmail: string; readonly onCancelled: () => void }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const cancel = async () => {
    setBusy(true);
    setError(null);
    try {
      await cancelEmailChange();
      onCancelled();
    } catch (err) {
      setError(serverErrorMessage(err, 'Could not cancel the change'));
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="space-y-2" data-testid="email-change-pending">
      <p className="text-text-secondary">
        If {newEmail} can receive mail, a confirmation link is on its way. Open it in this browser while signed in to this account.
      </p>
      <Button type="button" variant="secondary" onClick={cancel} disabled={busy}>Cancel the change</Button>
      {error && <p role="alert" className="text-bad-text">{error}</p>}
    </div>
  );
}

// Moves the account to a new address: the link goes to the new address and works only for this
// account; the old address is told, with a link that undoes the move for 72 hours.
export function ChangeEmailForm({ twoStepOn }: { readonly twoStepOn: boolean }) {
  const queryClient = useQueryClient();
  const pending = useEmailChange();
  const [newEmail, setNewEmail] = useState('');
  const [password, setPassword] = useState('');
  const [code, setCode] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const refresh = () => void queryClient.invalidateQueries({ queryKey: ['email-change'] });

  const submit = async (event: FormEvent) => {
    event.preventDefault();
    setBusy(true);
    setError(null);
    try {
      await requestEmailChange(newEmail.trim(), password, twoStepOn ? code : undefined);
      setPassword('');
      setCode('');
      refresh();
    } catch (err) {
      setError(serverErrorCode(err) === 'use_reset_link' ? NO_PASSWORD : serverErrorMessage(err, 'Could not start the change'));
    } finally {
      setBusy(false);
    }
  };

  if (pending.isLoading) return <Loader2 className="w-4 h-4 animate-spin" aria-label="Loading" />;
  if (pending.data) return <Pending newEmail={pending.data.newEmail} onCancelled={refresh} />;
  return (
    <form className="space-y-3" onSubmit={submit} aria-label="Change email">
      <Field label="New email address" type="email" autoComplete="email" value={newEmail} onChange={setNewEmail} />
      <Field label="Password" type="password" autoComplete="current-password" value={password} onChange={setPassword} />
      {twoStepOn && <CodeField value={code} onChange={setCode} />}
      <Button type="submit" disabled={busy || !newEmail || !password}>
        {busy && <Loader2 className="w-4 h-4 animate-spin" aria-hidden="true" />} Change email
      </Button>
      {error && <p role="alert" className="text-bad-text">{error}</p>}
    </form>
  );
}
