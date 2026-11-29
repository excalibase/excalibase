import { useState } from 'react';
import { Button } from '../../Button';
import { resetTwoStep } from '../../../api/studioMfa';
import { serverErrorMessage } from '../../../utils/serverError';
import { Card } from './UserDetailSections';

// Clears this account's two-step sign-in for the person who lost their device and recovery codes.
// The server logs it with the admin's name; the account signs in with its password afterwards.
export function ResetTwoStepCard({ userId }: { readonly userId: string }) {
  const [asking, setAsking] = useState(false);
  const [busy, setBusy] = useState(false);
  const [done, setDone] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const reset = async () => {
    setBusy(true);
    setError(null);
    try {
      await resetTwoStep(userId);
      setDone(true);
      setAsking(false);
    } catch (err) {
      setError(serverErrorMessage(err, 'The reset failed'));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Card title="Two-step sign-in">
      <p className="mb-3 text-sm text-text-secondary">Turns off the account's two-step sign-in so it can sign in with its password and set it up again. The reset is recorded in the audit log.</p>
      {done && <output className="mb-3 block text-sm text-green-400">Two-step sign-in was reset.</output>}
      {error && <p role="alert" className="mb-3 text-sm text-red-400">{error}</p>}
      {asking ? (
        <div className="flex items-center gap-2">
          <Button size="sm" variant="danger" disabled={busy} onClick={() => void reset()}>Confirm reset</Button>
          <Button size="sm" variant="ghost" disabled={busy} onClick={() => setAsking(false)}>Cancel</Button>
        </div>
      ) : (
        <Button size="sm" variant="secondary" onClick={() => { setDone(false); setAsking(true); }}>Reset two-step sign-in</Button>
      )}
    </Card>
  );
}
