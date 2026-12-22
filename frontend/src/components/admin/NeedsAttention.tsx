import { Link } from 'react-router-dom';
import { AdminReadFailed } from './AdminReadFailed';
import { LoadingRows } from '../project/v2/ProjectPage';
import { useBehaviourReviews, useFailedProjects, useOverview, useStuckAccountDeletions, useStuckContainers, useSuspensions } from '../../hooks/useAdminConsole';
import { BehaviourColumn } from './attention/BehaviourColumn';
import { NetRawBanner } from './attention/NetRawBanner';
import { FailedColumn, SignupsColumn, StuckAccountsColumn, StuckColumn, SuspendedColumn } from './attention/AttentionColumns';
import type { ProjectBrief } from '../../api/adminConsole';
import { AccountStatusBadge } from './AccountStatusBadge';

const cores = (value?: number) => (value ? `${value.toFixed(2)} cores` : '—');
const mib = (value?: number) => (value ? `${Math.round(value)} MiB` : '—');
const rate = (value?: number) => (value ? `${(value / 1024).toFixed(1)} KiB/s` : '—');

function Section({ title, children }: { readonly title: string; readonly children: React.ReactNode }) {
  return (
    <div className="bg-bg-secondary border border-border-primary rounded-lg p-4 space-y-2">
      <h3 className="text-xs uppercase tracking-wide text-text-tertiary">{title}</h3>
      {children}
    </div>
  );
}

function TopList({ title, rows, value }: { readonly title: string; readonly rows: ProjectBrief[]; readonly value: (row: ProjectBrief) => string }) {
  return (
    <Section title={title}>
      {rows.length === 0 && <p className="text-sm text-text-tertiary">No live samples.</p>}
      <ul className="space-y-1.5">
        {rows.map((row) => (
          <li key={row.projectId} className="flex items-center justify-between gap-2 text-sm">
            <div className="min-w-0">
              <Link className="font-medium hover:underline" to={`/admin?project=${row.projectId}`}>
                {row.projectName || row.projectId}
              </Link>
              <div className="text-xs text-text-tertiary truncate">{row.ownerEmail}</div>
            </div>
            <div className="flex items-center gap-2 shrink-0">
              {row.ownerStatus !== 'active' && <AccountStatusBadge status={row.ownerStatus} />}
              <span className="text-text-secondary">{value(row)}</span>
            </div>
          </li>
        ))}
      </ul>
    </Section>
  );
}

// First on the page: what an operator should look at before anything else.
export function NeedsAttention() {
  const { data, isLoading, error, refetch } = useOverview();
  const suspended = useSuspensions();
  const failed = useFailedProjects();
  const stuck = useStuckContainers();
  const stuckAccounts = useStuckAccountDeletions();
  const behaviour = useBehaviourReviews();
  if (isLoading) {
    return (
      <LoadingRows label="Loading" />
    );
  }
  if (error || !data) {
    return (
      <AdminReadFailed what="The overview" error={error} onRetry={() => { void refetch(); }} />
    );
  }
  const behaviourQuiet = behaviour.isSuccess && (behaviour.data?.items ?? []).length === 0 && behaviour.data?.detection?.state === 'ok';
  const lists = [suspended, failed, stuck, stuckAccounts];
  const quiet = lists.every((query) => query.isSuccess && (query.data?.pages[0]?.total ?? 0) === 0) && behaviourQuiet && data.signups24h === 0;
  // Only a count that every list has answered; while one loads or has failed it is unknown, not zero.
  const known = [...lists, behaviour].every((query) => query.isSuccess);
  const open = known
    ? lists.reduce((sum, query) => sum + (query.data?.pages[0]?.total ?? 0), 0) + (behaviour.data?.items ?? []).length
    : null;
  return (
    <div className="space-y-4">
      <p className="text-sm text-text-secondary"><span>{open ?? '—'} open</span></p>
      <NetRawBanner />
      {quiet && <p className="text-sm text-text-secondary">Nothing needs attention.</p>}
      <div className="grid grid-cols-1 lg:grid-cols-2 xl:grid-cols-3 2xl:grid-cols-6 gap-3 items-start">
        <SignupsColumn signups={data.signups24h} domains={data.signupDomains} />
        <SuspendedColumn query={suspended} />
        <FailedColumn query={failed} />
        <StuckColumn query={stuck} />
        <StuckAccountsColumn query={stuckAccounts} />
        <BehaviourColumn />
      </div>
      <div className="grid grid-cols-1 lg:grid-cols-3 gap-3">
        <TopList title="Top CPU" rows={data.topCpu} value={(row) => cores(row.cpuCores)} />
        <TopList title="Top memory" rows={data.topMemory} value={(row) => mib(row.memoryMb)} />
        <div className="space-y-2">
          <TopList title="Top egress" rows={data.topEgress} value={(row) => rate(row.egressBytesPerSec)} />
          {data.topEgress.length === 0 && (
            <p className="text-xs text-text-tertiary">Egress is recorded on single-host installs only.</p>
          )}
        </div>
      </div>
    </div>
  );
}
