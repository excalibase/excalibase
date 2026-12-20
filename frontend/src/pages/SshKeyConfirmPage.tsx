import { useEffect, useState } from 'react';
import { useLocation, useNavigate } from 'react-router-dom';
import { tokenFromFragment } from '../api/account';
import { confirmSshKey, forgetSshKeyToken, heldSshKeyToken, holdSshKeyToken, SSH_KEY_CONFIRM_PATH, SSH_KEYS_PATH, type SshKey } from '../api/sshKeys';
import { AuthAlert, AuthButton, AuthHeading, AuthLink } from '../components/auth/v2/AuthParts';
import { useDocumentTitle } from '../hooks/useDocumentTitle';
import { useFeatureEnabled } from '../hooks/useDeploymentMode';
import { useAuthStore } from '../stores/auth-store';
import { serverErrorMessage } from '../utils/serverError';
import { NotFoundPage } from './NotFoundPage';

type State = { kind: 'ask' } | { kind: 'busy' } | { kind: 'done'; key: SshKey } | { kind: 'failed'; message: string };

const signedOut = (err: unknown): boolean => (err as { response?: { status?: number } }).response?.status === 401;

// Opened from the mail of an account with no password. The key is added only when the person presses the
// button: the same mail arrives if someone else used their session, so opening the link must not be enough.
export function SshKeyConfirmPage() {
  useDocumentTitle('Confirm your SSH key');
  const { hash } = useLocation();
  const navigate = useNavigate();
  const isAuthenticated = useAuthStore((s) => s.isAuthenticated);
  const offered = useFeatureEnabled('sshbastion');
  // Read once: the address loses the token right after the first render.
  const [token] = useState(() => tokenFromFragment(hash) || heldSshKeyToken());
  const [state, setState] = useState<State>({ kind: 'ask' });

  useEffect(() => {
    if (hash) navigate(SSH_KEY_CONFIRM_PATH, { replace: true });
  }, [hash, navigate]);

  useEffect(() => {
    if (!token || isAuthenticated) return;
    holdSshKeyToken(token);
    navigate('/login', { replace: true });
  }, [token, isAuthenticated, navigate]);

  if (isAuthenticated && offered.isLoading) return <p role="status">Loading…</p>;
  if (isAuthenticated ? !offered.enabled : !token) return <NotFoundPage />;

  const confirm = async () => {
    setState({ kind: 'busy' });
    // Kept until the server answers: a session that expired sends the person to sign in first.
    holdSshKeyToken(token);
    try {
      const key = await confirmSshKey(token);
      forgetSshKeyToken();
      setState({ kind: 'done', key });
    } catch (err) {
      if (!signedOut(err)) forgetSshKeyToken();
      setState({ kind: 'failed', message: serverErrorMessage(err, 'Could not add the key') });
    }
  };

  return (
    <div className="space-y-4" data-testid="ssh-key-confirm">
      <AuthHeading title="Confirm your SSH key" />
      {!token && <AuthAlert>This link is incomplete.</AuthAlert>}
      {token && (state.kind === 'ask' || state.kind === 'busy') && (
        <>
          <p className="text-text-secondary">Add the key only if you asked for it just now. If you did not, close this page: without this button the key is never added.</p>
          <AuthButton type="button" label="Yes, add this key" busy={state.kind === 'busy'} disabled={state.kind === 'busy'} onClick={() => { void confirm(); }} />
        </>
      )}
      {state.kind === 'done' && (
        <output className="block break-words text-text-secondary" data-testid="ssh-key-confirmed">
          The key {state.key.name} ({state.key.fingerprint}) is added. It can be used in about 10 seconds.
        </output>
      )}
      {state.kind === 'failed' && <AuthAlert>{state.message}. The link works once, for 30 minutes, and only while you are signed in as the account that asked.</AuthAlert>}
      <AuthLink to={SSH_KEYS_PATH}>See your SSH keys</AuthLink>
    </div>
  );
}
