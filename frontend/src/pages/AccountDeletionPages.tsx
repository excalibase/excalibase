import { useEffect, useState } from 'react';
import { Link, useLocation, useNavigate } from 'react-router-dom';
import { Loader2 } from 'lucide-react';
import { Button } from '../components/Button';
import { cancelAccountDeletion, confirmAccountDeletion, tokenFromFragment } from '../api/accountDelete';
import { SCHEDULED_PATH } from '../components/account/DeleteAccountSection';
import { useAuthStore } from '../stores/auth-store';
import { useDocumentTitle } from '../hooks/useDocumentTitle';
import { serverErrorMessage } from '../utils/serverError';
import { formatInstant } from '../utils/instant';

// The public pages of an account's deletion (EXC-989): where the mailed links land, and where a request ends.

const INCOMPLETE = 'This link is incomplete. Open it again from the email.';

function SignInLink() {
  return <Link to="/login" className="text-sm text-purple-400 hover:text-purple-300">Sign in</Link>;
}

function Alert({ text }: { readonly text: string }) {
  return <p role="alert" className="rounded-lg border border-bad-border bg-bad-surface px-4 py-3 text-sm text-bad-text">{text}</p>;
}

// The token is read once and the fragment dropped, so it does not stay in the address bar or the history.
function useMailedToken(): string {
  const location = useLocation();
  const navigate = useNavigate();
  const [token] = useState(() => tokenFromFragment(location.hash));
  const hasFragment = location.hash !== '';
  useEffect(() => {
    if (hasFragment) navigate({ pathname: location.pathname }, { replace: true, state: location.state });
  }, [hasFragment, navigate, location.pathname, location.state]);
  return token;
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
        <h2 className="text-lg font-semibold text-text-primary">Your account is back</h2>
        <p className="text-sm text-text-secondary">
          The deletion is cancelled and your projects are being brought back. Sign in again: your old sessions, tokens and keys stay revoked, so make new ones where you need them.
        </p>
        <SignInLink />
      </div>
    );
  }
  return (
    <div className="space-y-4">
      <h2 className="text-lg font-semibold text-text-primary">Keep your account</h2>
      {error && <Alert text={error} />}
      {token && (
        <>
          <p className="text-sm text-text-secondary">Your account is scheduled for deletion. Cancel it to keep the account and its projects.</p>
          <Button type="button" className="flex w-full items-center justify-center gap-2" disabled={busy} onClick={() => void cancel()}>
            {busy && <Loader2 className="h-4 w-4 animate-spin" aria-hidden="true" />} Keep my account
          </Button>
        </>
      )}
    </div>
  );
}

// The link mailed to an account with no password: it confirms the request, in the browser that is signed in.
export function ConfirmDeletionPage() {
  useDocumentTitle('Confirm account deletion');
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
      navigate(SCHEDULED_PATH, { replace: true, state: { dueAt: outcome.status === 'pending' ? outcome.dueAt : undefined, sessionEnded: true } });
    } catch (err) {
      setError(serverErrorMessage(err, 'Could not confirm the deletion'));
      setBusy(false);
    }
  };

  if (!signedIn) {
    return (
      <div data-testid="confirm-sign-in-first" className="space-y-3">
        <h2 className="text-lg font-semibold text-text-primary">Confirm account deletion</h2>
        <p className="text-sm text-text-secondary">Sign in in this browser first, then open the link from the email again.</p>
        <SignInLink />
      </div>
    );
  }
  return (
    <div className="space-y-4">
      <h2 className="text-lg font-semibold text-text-primary">Confirm account deletion</h2>
      {error && <Alert text={error} />}
      {token && (
        <>
          <p className="text-sm text-text-secondary">
            Your account is switched off at once and you are signed out everywhere. You can still cancel from the link we email you, until the grace period ends.
          </p>
          <Button type="button" variant="danger" className="flex w-full items-center justify-center gap-2" disabled={busy} onClick={() => void confirm()}>
            {busy && <Loader2 className="h-4 w-4 animate-spin" aria-hidden="true" />} Delete my account
          </Button>
        </>
      )}
    </div>
  );
}

// Where a request ends: the session is gone, so the page is public and says how to cancel.
export function DeletionScheduledPage() {
  useDocumentTitle('Account deletion scheduled');
  const state = useLocation().state as { dueAt?: string; sessionEnded?: boolean } | null;
  const dueAt = state?.dueAt;
  const sessionEnded = state?.sessionEnded === true;
  const clearAuth = useAuthStore((store) => store.clearAuth);
  // Cleared here, not by the page that asked: a signed-out state there would send the person to sign in first.
  useEffect(() => {
    if (sessionEnded) clearAuth();
  }, [sessionEnded, clearAuth]);
  return (
    <div data-testid="deletion-scheduled" className="space-y-3">
      <h2 className="text-lg font-semibold text-text-primary">Account deletion scheduled</h2>
      <p className="text-sm text-text-secondary">
        {dueAt ? `Your account will be deleted on ${formatInstant(dueAt)}.` : 'Your account will be deleted in 7 days.'}{' '}
        You are signed out everywhere. To keep the account, open the cancel link we emailed you before then.
      </p>
    </div>
  );
}
