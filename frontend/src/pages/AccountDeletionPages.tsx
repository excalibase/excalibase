import { useEffect, useState } from 'react';
import { useLocation, useNavigate } from 'react-router-dom';
import { AuthAlert, AuthButton, AuthHeading, AuthLink } from '../components/auth/v2/AuthParts';
import { cancelAccountDeletion, confirmAccountDeletion } from '../api/accountDelete';
import { DeleteNowForm } from './AccountDeleteNowPages';
import { INCOMPLETE_LINK as INCOMPLETE, useMailedToken } from './useMailedToken';
import { SCHEDULED_PATH } from '../components/account/DeleteAccountSection';
import { useAuthStore } from '../stores/auth-store';
import { useDocumentTitle } from '../hooks/useDocumentTitle';
import { serverErrorMessage } from '../utils/serverError';
import { formatInstant } from '../utils/instant';

// The public pages of an account's deletion (EXC-989): where the mailed links land, and where a request ends.

function SignInLink() {
  return <AuthLink to="/login">Sign in</AuthLink>;
}

function Alert({ text }: { readonly text: string }) {
  return <AuthAlert>{text}</AuthAlert>;
}

// The mailed cancel link: the account is switched off, so this works without a session.
export function CancelDeletionPage() {
  useDocumentTitle('Keep your account');
  const token = useMailedToken();
  const [error, setError] = useState<string | null>(token ? null : INCOMPLETE);
  const [busy, setBusy] = useState(false);
  const [done, setDone] = useState(false);

  const cancel = async () => {
    setBusy(true);
    setError(null);
    try {
      await cancelAccountDeletion(token);
      setDone(true);
    } catch (err) {
      setError(serverErrorMessage(err, 'Could not cancel the deletion'));
    } finally {
      setBusy(false);
    }
  };

  if (done) {
    return (
      <div data-testid="deletion-cancelled" className="space-y-3">
        <AuthHeading title="Your account is back" />
        <p className="text-sm text-text-secondary">
          The deletion is cancelled and your projects are being brought back. Sign in again: your old sessions, tokens and keys stay revoked, so make new ones where you need them.
        </p>
        <p className="text-sm text-text-secondary">
          Your databases and apps were paused for the deletion and do not start by themselves. After you sign in, open the project, press Resume database, then start the apps that were running with one button. A project without a database has only the button.
        </p>
        <SignInLink />
      </div>
    );
  }
  return (
    <div className="space-y-4">
      <AuthHeading title="Keep your account" />
      {error && <Alert text={error} />}
      {token && (
        <>
          <p className="text-sm text-text-secondary">Your account is scheduled for deletion. Cancel it to keep the account and its projects.</p>
          <AuthButton type="button" busy={busy} label="Keep my account" disabled={busy} onClick={() => void cancel()} />
          <DeleteNowForm token={token} />
        </>
      )}
    </div>
  );
}

// The link mailed to an account with no password: it confirms the request, in the browser that is signed in.
export function ConfirmDeletionPage() {
  useDocumentTitle('Confirm account deletion');
  const { hash } = useLocation();
  // Read on the first render, before useMailedToken takes the fragment out of the address.
  const [deleteNow] = useState(() => new URLSearchParams(hash.slice(1)).get('now') === '1');
  const token = useMailedToken();
  const signedIn = useAuthStore((state) => state.isAuthenticated);
  const navigate = useNavigate();
  const [error, setError] = useState<string | null>(token ? null : INCOMPLETE);
  const [busy, setBusy] = useState(false);

  const confirm = async () => {
    setBusy(true);
    setError(null);
    try {
      const outcome = await confirmAccountDeletion(token);
      navigate(SCHEDULED_PATH, { replace: true, state: { dueAt: outcome.status === 'pending' ? outcome.dueAt : undefined, deleteNow: outcome.status === 'deleting', sessionEnded: true } });
    } catch (err) {
      setError(serverErrorMessage(err, 'Could not confirm the deletion'));
      setBusy(false);
    }
  };

  if (!signedIn) {
    return (
      <div data-testid="confirm-sign-in-first" className="space-y-3">
        <AuthHeading title="Confirm account deletion" />
        <p className="text-sm text-text-secondary">Sign in in this browser first, then open the link from the email again.</p>
        <SignInLink />
      </div>
    );
  }
  return (
    <div className="space-y-4">
      <AuthHeading title="Confirm account deletion" />
      {error && <Alert text={error} />}
      {token && (
        <>
          {deleteNow ? (
            <p data-testid="confirm-delete-now" className="text-sm text-text-secondary">
              Your account, its projects and their backups are removed at once. There is no wait and no way back: they cannot be brought back.
            </p>
          ) : (
            <p className="text-sm text-text-secondary">
              Your account is switched off at once and you are signed out everywhere. You can still cancel from the link we email you, until the grace period ends.
            </p>
          )}
          <AuthButton type="button" danger busy={busy} label="Delete my account" disabled={busy} onClick={() => void confirm()} />
        </>
      )}
    </div>
  );
}

// Where a request ends: the session is gone, so the page is public and says how to cancel.
export function DeletionScheduledPage() {
  useDocumentTitle('Account deletion scheduled');
  const state = useLocation().state as { dueAt?: string; sessionEnded?: boolean; deleteNow?: boolean } | null;
  const dueAt = state?.dueAt;
  const sessionEnded = state?.sessionEnded === true;
  const clearAuth = useAuthStore((store) => store.clearAuth);
  // Cleared here, not by the page that asked: a signed-out state there would send the person to sign in first.
  useEffect(() => {
    if (sessionEnded) clearAuth();
  }, [sessionEnded, clearAuth]);
  if (state?.deleteNow) {
    return (
      <div data-testid="deletion-now" className="space-y-3">
        <AuthHeading title="Your account is being deleted now" />
        <p className="text-sm text-text-secondary">
          You are signed out everywhere. Your account, its projects and their backups are being removed, and this cannot be undone. We email you when it is done.
        </p>
      </div>
    );
  }
  return (
    <div data-testid="deletion-scheduled" className="space-y-3">
      <AuthHeading title="Account deletion scheduled" />
      <p className="text-sm text-text-secondary">
        {dueAt ? `Your account will be deleted on ${formatInstant(dueAt)}.` : 'Your account will be deleted in 7 days.'}{' '}
        You are signed out everywhere. To keep the account, open the cancel link we emailed you before then.
      </p>
    </div>
  );
}
