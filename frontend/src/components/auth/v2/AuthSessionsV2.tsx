import { useParams } from 'react-router-dom';
import { Loader2 } from 'lucide-react';
import { useAuthSessions } from '../../../hooks/useAuthUsers';
import { serverErrorMessage } from '../../../utils/serverError';
import { formatInstant, parseInstant } from '../../../utils/instant';
import type { AuthSession } from '../../../types/authUsers';
import { Alert, PageHeader } from '../../ui/v2/PageParts';

const head = 'px-4 py-2 text-left text-xs font-medium text-text-secondary';

function SessionTable({ label, last, sessions, status }: { readonly label: string; readonly last: string; readonly sessions: readonly AuthSession[]; readonly status?: (session: AuthSession) => string }) {
  return (
    <div className="overflow-x-auto rounded-lg border border-border-primary">
      <table className="w-full text-sm">
        <caption className="sr-only">{label}</caption>
        <thead className="bg-surface-card">
          <tr>
            <th scope="col" className={head}>User</th>
            <th scope="col" className={head}>Signed in</th>
            {status && <th scope="col" className={head}>Status</th>}
            <th scope="col" className={head}>{last}</th>
          </tr>
        </thead>
        <tbody>
          {sessions.map((session) => (
            <tr key={session.id} className="border-t border-border-primary">
              <td className="px-4 py-2 text-text-primary">{session.email}</td>
              <td className="px-4 py-2 text-xs text-text-tertiary">{formatInstant(session.created_at)}</td>
              {status && <td className="px-4 py-2 text-xs text-text-secondary">{status(session)}</td>}
              <td className="px-4 py-2 text-xs text-text-tertiary">{formatInstant(session.expiry_date)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

// A session that is revoked, or whose expiry is not in the future.
const isLive = (session: AuthSession, now: number) => !session.revoked && parseInstant(session.expiry_date) > now;

// The project's sign-in sessions: the live ones, then those that have ended.
export function AuthSessionsV2() {
  const { projectId = '' } = useParams<{ projectId: string }>();
  const sessions = useAuthSessions(projectId);
  const now = Date.now();
  const active = (sessions.data ?? []).filter((session) => isLive(session, now));
  const ended = (sessions.data ?? []).filter((session) => !isLive(session, now));
  return (
    <div className="space-y-4" data-testid="auth-sessions-page">
      <PageHeader title="Sessions" description="Where this project's users are signed in." />
      {sessions.error && <Alert>{serverErrorMessage(sessions.error, 'The sessions could not be loaded')}</Alert>}
      {sessions.isPending && <Loader2 className="mx-auto h-6 w-6 animate-spin text-purple-400" aria-label="Loading sessions" />}
      {sessions.data && (
        <>
          <section aria-labelledby="sessions-active" className="space-y-2">
            <h2 id="sessions-active" className="text-sm font-semibold text-text-primary">{`Active (${active.length})`}</h2>
            {active.length === 0 ? <p className="text-sm text-text-tertiary">No active sessions.</p> : <SessionTable label="Active sessions" last="Expires" sessions={active} />}
          </section>
          {ended.length > 0 && (
            <section aria-labelledby="sessions-ended" className="space-y-2">
              <h2 id="sessions-ended" className="text-sm font-semibold text-text-primary">{`Expired or revoked (${ended.length})`}</h2>
              <SessionTable label="Expired or revoked sessions" last="Ended" sessions={ended} status={(session) => (session.revoked ? 'Revoked' : 'Expired')} />
            </section>
          )}
        </>
      )}
    </div>
  );
}
