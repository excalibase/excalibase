import { useState } from 'react';
import { AuthAlert, AuthButton, AuthHeading } from '../components/auth/v2/AuthParts';
import { deleteAccountNow, deleteAccountNowByLink } from '../api/accountDelete';
import { DeleteNowWordsField, isDeleteNowWords } from '../components/account/AccountTimingChoice';
import { EMPTY_REAUTH, ReauthFields, toProof } from '../components/account/ReauthFields';
import { useDocumentTitle } from '../hooks/useDocumentTitle';
import { serverErrorMessage } from '../utils/serverError';
import { INCOMPLETE_LINK, useMailedToken } from './useMailedToken';

// Delete now during the 7 days (EXC-1111c). The account is switched off, so these pages are public: the mailed
// cancel token names the account, and its password (and second step) is asked again.

const NOW_BUTTON = 'Delete my account now';

function Started({ text }: { readonly text: string }) {
  return (
    <div data-testid="deletion-now-started" className="space-y-3">
      <AuthHeading title="Your account is being deleted now" />
      <p className="text-sm text-text-secondary">{text}</p>
    </div>
  );
}

// The cancel page's second choice: a button that opens the form, so keeping the account stays the first thing offered.
export function DeleteNowForm({ token }: { readonly token: string }) {
  const [open, setOpen] = useState(false);
  const [reauth, setReauth] = useState(EMPTY_REAUTH);
  const [words, setWords] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [outcome, setOutcome] = useState<'deleting' | 'mailed' | null>(null);

  const submit = async (event: React.FormEvent) => {
    event.preventDefault();
    setBusy(true);
    setError(null);
    try {
      const answer = await deleteAccountNow({ ...toProof(reauth), token, confirmNow: words.trim() });
      setOutcome(answer.status === 'deleting' ? 'deleting' : 'mailed');
    } catch (err) {
      setError(serverErrorMessage(err, 'Could not delete the account'));
    } finally {
      setBusy(false);
    }
  };

  if (outcome === 'deleting') {
    return <Started text="Your account, its projects and their backups are being removed, and this cannot be undone. We email you when it is done." />;
  }
  if (outcome === 'mailed') {
    return (
      <p data-testid="deletion-now-mailed" className="text-sm text-text-secondary">
        We emailed you a link to confirm. It works for 30 minutes. Until you open it, nothing is deleted.
      </p>
    );
  }
  if (!open) {
    return <button type="button" className="text-sm text-bad-text underline" onClick={() => setOpen(true)}>Delete now instead of waiting</button>;
  }
  return (
    <form className="space-y-3 border-t border-border-subtle pt-3" onSubmit={(event) => void submit(event)}>
      <p className="text-sm text-text-secondary">
        This deletes your account, its projects and their backups now, with no way back. Enter your password. Signed up with Google or GitHub and never set one? Leave it empty: we email you a link to confirm.
      </p>
      <ReauthFields value={reauth} onChange={setReauth} twoStepOn={true} />
      <DeleteNowWordsField value={words} onChange={setWords} />
      {error && <AuthAlert>{error}</AuthAlert>}
      <AuthButton type="submit" danger busy={busy} label={NOW_BUTTON} disabled={busy || !isDeleteNowWords(words)} />
    </form>
  );
}

// The second link, mailed to an account with no password: pressing the button deletes the account now.
export function DeleteNowLinkPage() {
  useDocumentTitle('Delete your account now');
  const token = useMailedToken();
  const [error, setError] = useState<string | null>(token ? null : INCOMPLETE_LINK);
  const [busy, setBusy] = useState(false);
  const [done, setDone] = useState(false);

  const confirm = async () => {
    setBusy(true);
    setError(null);
    try {
      await deleteAccountNowByLink(token);
      setDone(true);
    } catch (err) {
      setError(serverErrorMessage(err, 'Could not delete the account'));
    } finally {
      setBusy(false);
    }
  };

  if (done) return <Started text="Your account, its projects and their backups are being removed, and this cannot be undone. We email you when it is done." />;
  return (
    <div className="space-y-4">
      <AuthHeading title="Delete your account now" />
      {error && <AuthAlert>{error}</AuthAlert>}
      {token && (
        <>
          <p className="text-sm text-text-secondary">Your account, its projects and their backups are removed for good, with no way back.</p>
          <AuthButton type="button" danger busy={busy} label="Delete the account now" disabled={busy} onClick={() => void confirm()} />
        </>
      )}
    </div>
  );
}
