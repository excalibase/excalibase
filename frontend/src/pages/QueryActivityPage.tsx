import { useState } from 'react';
import { useParams } from 'react-router-dom';
import { Loader2, Activity } from 'lucide-react';
import { Heading } from '../components/ui/Heading';
import { ConfirmModal } from '../components/ui/ConfirmModal';
import { useCancelQuery, useExplain, useQueryActivity } from '../hooks/useQueryActivity';
import { serverErrorMessage } from '../utils/serverError';
import { toast } from '../utils/toast';
import { formatActivityDuration, isCancellable, type ActivityReport, type ActivitySession, type LockNode } from '../utils/queryActivity';

export interface ActivityHeaderProps {
  readonly actions?: React.ReactNode;
}

function V1Header() {
  return (
    <Heading level={3} className="text-lg font-semibold text-text-primary flex items-center gap-2">
      <Activity className="w-5 h-5 text-purple-400" /> Running queries
    </Heading>
  );
}

export function QueryActivityPage() {
  return <QueryActivityView Header={V1Header} />;
}

// The page with its header supplied by the caller; Studio v2 passes its own heading.
export function QueryActivityView({ Header }: { readonly Header: React.ComponentType<ActivityHeaderProps> }) {
  const { projectId = '' } = useParams<{ projectId: string }>();
  const { data: report, isLoading, error } = useQueryActivity(projectId);
  return (
    <div data-testid="query-activity-page" className="space-y-4">
      <Header />
      {isLoading && <Loader2 className="w-5 h-5 animate-spin text-text-tertiary mx-auto my-12" />}
      {error && !report && (
        <p role="alert" className="py-12 text-center text-sm text-red-400">
          {serverErrorMessage(error, 'Could not read the running queries')}
        </p>
      )}
      {report && <ActivityBody projectId={projectId} report={report} />}
    </div>
  );
}

function ActivityBody({ projectId, report }: { readonly projectId: string; readonly report: ActivityReport }) {
  return (
    <>
      {report.locks.length > 0 && <LockTree locks={report.locks} />}
      {report.sessions.length === 0 ? (
        <p className="py-12 text-center text-sm text-text-secondary">Nothing is running in this database.</p>
      ) : (
        <SessionTable projectId={projectId} report={report} />
      )}
      {report.total > report.sessions.length && (
        <p className="text-xs text-text-tertiary">
          Showing the {report.sessions.length} longest-running of {report.total} sessions.
        </p>
      )}
      <p className="text-xs text-text-tertiary">
        PostgreSQL only. Statement text comes from query statistics and is normalized: values are replaced by placeholders, and
        a statement that is not in the statistics has no text. Only this project&apos;s own sessions are listed.
      </p>
    </>
  );
}

function LockTree({ locks }: { readonly locks: LockNode[] }) {
  return (
    <section className="bg-surface-card border border-border-primary rounded-xl p-4">
      <Heading level={4} className="text-sm font-semibold text-text-primary mb-2">Waiting on a lock</Heading>
      <ul aria-label="Who blocks whom" className="text-sm space-y-1">
        {locks.map((node) => <LockItem key={node.pid} node={node} />)}
      </ul>
    </section>
  );
}

function lockText(node: LockNode): string {
  if (node.hidden) return 'not a session of this project';
  const waits = node.waitEvent ? `, waits on ${node.waitEvent}` : '';
  return `${node.role ?? ''} ${node.state ?? ''}${waits}`;
}

function LockItem({ node }: { readonly node: LockNode }) {
  return (
    <li>
      <span className="font-mono text-text-primary">{node.pid}</span>{' '}
      <span className="text-text-secondary">
        {lockText(node)}
      </span>
      {node.blocking && node.blocking.length > 0 && (
        <ul className="ml-5 border-l border-border-primary pl-3 space-y-1">
          {node.blocking.map((child) => <LockItem key={child.pid} node={child} />)}
        </ul>
      )}
    </li>
  );
}

function SessionTable({ projectId, report }: { readonly projectId: string; readonly report: ActivityReport }) {
  return (
    <div className="overflow-x-auto bg-surface-card border border-border-primary rounded-xl">
      <table className="w-full text-sm">
        <thead>
          <tr className="text-text-tertiary border-b border-border-primary text-left">
            <th className="py-2 px-4 font-medium">Statement</th>
            <th className="py-2 px-4 font-medium">Role</th>
            <th className="py-2 px-4 font-medium">State</th>
            <th className="py-2 px-4 font-medium text-right">For</th>
            <th className="py-2 px-4 font-medium" />
          </tr>
        </thead>
        <tbody>
          {report.sessions.map((session) => (
            <SessionRow key={`${session.pid}-${session.backendStart}`} projectId={projectId} session={session} canCancel={report.canCancel} canExplain={report.canExplain} />
          ))}
        </tbody>
      </table>
    </div>
  );
}

function stateText(session: ActivitySession): string {
  return session.waitEventType === 'Lock' ? `${session.state}, waiting on a lock` : session.state;
}

interface SessionRowProps {
  readonly projectId: string;
  readonly session: ActivitySession;
  readonly canCancel: boolean;
  readonly canExplain: boolean;
}

function SessionRow({ projectId, session, canCancel, canExplain }: SessionRowProps) {
  const [asking, setAsking] = useState(false);
  const cancel = useCancelQuery(projectId);
  const explain = useExplain(projectId);
  const text = session.statementAvailable ? session.statement : undefined;
  return (
    <tr className="border-b border-border-primary last:border-0 align-top">
      <td className="py-3 px-4 font-mono text-xs max-w-xl whitespace-pre-wrap break-words">
        {session.lastStatement && <span className="block mb-1 text-text-tertiary">last statement</span>}
        {text ?? <span className="text-text-tertiary">{session.note ?? 'statement text not available'}</span>}
        {session.statementTruncated && <span className="block mt-1 text-text-tertiary">Text cut here, so it cannot be planned.</span>}
        {explain.data && <pre className="mt-2 p-2 rounded bg-surface-secondary text-text-secondary overflow-x-auto">{explain.data.join('\n')}</pre>}
        {explain.error && <p role="alert" className="mt-2 text-red-400">{serverErrorMessage(explain.error, 'No plan')}</p>}
      </td>
      <td className="py-3 px-4 text-text-secondary">{session.role}</td>
      <td className="py-3 px-4 text-text-secondary">{stateText(session)}</td>
      <td className="py-3 px-4 text-right text-yellow-400">{formatActivityDuration(session.durationMs)}</td>
      <td className="py-3 px-4 space-x-2 whitespace-nowrap">
        {text && canExplain && !session.statementTruncated && (
          <button type="button" disabled={explain.isPending} onClick={() => explain.mutate(text)} className="px-2 py-1 rounded-md text-xs border border-border-primary text-text-secondary hover:text-text-primary">
            Show plan
          </button>
        )}
        {canCancel && !isCancellable(session) && session.state.startsWith('idle in transaction') && (
          <span className="text-xs text-text-tertiary">Holds locks but runs nothing: cannot be cancelled here, only by closing its connection.</span>
        )}
        {canCancel && isCancellable(session) && (
          <button type="button" onClick={() => setAsking(true)} className="px-2 py-1 rounded-md text-xs border border-red-400 text-red-400 hover:bg-red-500/10">
            Cancel query
          </button>
        )}
        <ConfirmModal
          open={asking}
          onClose={() => setAsking(false)}
          title="Cancel this query"
          message={`Session ${session.pid} stops its current statement. Its connection stays, and the cancel is recorded.`}
          confirmLabel="Cancel it"
          loading={cancel.isPending}
          onConfirm={() =>
            cancel.mutateAsync({ pid: session.pid, backendStart: session.backendStart }).then(
              () => {
                setAsking(false);
                toast.success('Query cancelled');
              },
              (err: unknown) => {
                setAsking(false);
                toast.error(serverErrorMessage(err, 'The server did not say why.'));
              },
            )
          }
        />
      </td>
    </tr>
  );
}
