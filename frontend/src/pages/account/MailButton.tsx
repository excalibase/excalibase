import { useState } from 'react';
import { Loader2 } from 'lucide-react';
import { mailFailure, sendPasswordReset, sendVerificationEmail } from '../../api/account';
import { Button } from '../../components/Button';

export interface MailAction {
  readonly run: () => Promise<string>;
  readonly failure: string;
}

// One button that sends a mail and then says what happened; failures stay on screen as an alert.
export function MailButton({ label, action }: { readonly label: string; readonly action: MailAction }) {
  const [busy, setBusy] = useState(false);
  const [done, setDone] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const click = async () => {
    setBusy(true);
    setError(null);
    try {
      setDone(await action.run());
    } catch (err) {
      setDone(null);
      setError(mailFailure(err, action.failure));
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="space-y-2">
      <Button type="button" variant="secondary" onClick={click} disabled={busy}>
        {busy && <Loader2 className="w-4 h-4 animate-spin" aria-hidden="true" />} {label}
      </Button>
      {done && <output className="block text-text-secondary">{done}</output>}
      {error && <p role="alert" className="text-bad-text">{error}</p>}
    </div>
  );
}

export const verifyAction: MailAction = {
  failure: 'Could not send the verification email. Try again later.',
  run: async () => {
    await sendVerificationEmail();
    return 'The verification email is on its way.';
  },
};

export const resetAction = (email: string): MailAction => ({
  failure: 'Could not send the reset link. Try again later.',
  run: async () => {
    const { expiresInMinutes } = await sendPasswordReset(email);
    const expiry = typeof expiresInMinutes === 'number' ? ` It expires in ${expiresInMinutes} minutes.` : '';
    return `If the address can receive mail, a reset link is on its way.${expiry}`;
  },
});
