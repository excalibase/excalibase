import { useEffect, useState } from 'react';
import { Badge } from '../ui/v2/Badge';
import { Loader2 } from 'lucide-react';
import { Button } from '../Button';
import { listSessions, revokeOtherSessions, revokeSession, type StudioSession } from '../../api/studioSessions';
import { serverErrorMessage } from '../../utils/serverError';

const METHOD_LABELS: Readonly<Record<string, string>> = {
  login: 'Password',
  'two-step': 'Two-step sign-in',
  registration: 'Sign-up',
  'oauth-google': 'Google',
  'oauth-github': 'GitHub',
};

const methodLabel = (method: string) => METHOD_LABELS[method] ?? method;

const when = (at?: string) => (at ? new Date(at).toLocaleString() : 'not yet');

function SessionRow({ session, busy, onSignOut }: { readonly session: StudioSession; readonly busy: boolean; readonly onSignOut: () => void }) {
  return (
    <li data-testid={`session-${session.id}`} className="flex items-start justify-between gap-3 py-2 border-b border-border-primary last:border-b-0">
      <div className="text-sm space-y-0.5">
        <p className="text-text-primary">
          {session.agent || 'Unknown browser'}
          {session.current && <span className="ml-2"><Badge tone="ok">This browser</Badge></span>}
        </p>
        <p className="text-text-tertiary">
          {methodLabel(session.method)}{session.network ? ` · ${session.network}` : ''} · signed in {when(session.createdAt)} · last used {when(session.lastUsed)}
        </p>
      </div>
      {!session.current && <Button type="button" variant="secondary" disabled={busy} onClick={onSignOut}>Sign out</Button>}
    </li>
  );
}

type Load = { readonly kind: 'loading' } | { readonly kind: 'failed' } | { readonly kind: 'ready'; readonly sessions: readonly StudioSession[] };

// The browser sessions signed in to this account (EXC-990). Access keys are not sessions: they live on their own page.
export function SessionsSection() {
  const [load, setLoad] = useState<Load>({ kind: 'loading' });
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  useEffect(() => {
    let cancelled = false;
    listSessions()
      .then((sessions) => { if (!cancelled) setLoad({ kind: 'ready', sessions }); })
      .catch(() => { if (!cancelled) setLoad({ kind: 'failed' }); });
    return () => { cancelled = true; };
  }, []);

  const act = async (action: () => Promise<void>, fallback: string) => {
    setBusy(true);
    setError(null);
    setNotice(null);
    try {
      await action();
    } catch (err) {
      setError(serverErrorMessage(err, fallback));
    } finally {
      setBusy(false);
    }
  };

  if (load.kind === 'loading') return <Loader2 className="w-4 h-4 animate-spin" aria-label="Loading" />;
  if (load.kind === 'failed') return <p role="alert" className="text-bad-text">Could not read your sessions.</p>;

  const keep = (predicate: (session: StudioSession) => boolean) =>
    setLoad({ kind: 'ready', sessions: load.sessions.filter(predicate) });
  const signOut = (id: string) => act(async () => {
    await revokeSession(id);
    keep((session) => session.id !== id);
  }, 'Could not sign that session out');
  const signOutOthers = () => act(async () => {
    const ended = await revokeOtherSessions();
    keep((session) => session.current);
    setNotice(`Signed out ${ended} other session${ended === 1 ? '' : 's'}.`);
  }, 'Could not sign out the other sessions');
  const hasOthers = load.sessions.some((session) => !session.current);

  return (
    <div className="space-y-3">
      <p className="text-text-secondary text-sm">Browsers signed in to your account. Access keys are not listed here; manage them on the Access tokens page.</p>
      <ul>
        {load.sessions.map((session) => (
          <SessionRow key={session.id} session={session} busy={busy} onSignOut={() => void signOut(session.id)} />
        ))}
      </ul>
      <Button type="button" variant="danger" disabled={busy || !hasOthers} onClick={() => void signOutOthers()}>Sign out everywhere else</Button>
      {notice && <p role="status" className="text-text-secondary">{notice}</p>}
      {error && <p role="alert" className="text-bad-text">{error}</p>}
    </div>
  );
}
