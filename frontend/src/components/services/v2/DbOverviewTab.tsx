import { useState } from 'react';
import { ProvisionFailure } from '../../shared/ProvisionFailure';
import { SupportLink } from '../../shared/SupportLink';
import { Link, useNavigate, useSearchParams } from 'react-router-dom';
import { Loader2, PauseCircle, PlayCircle } from 'lucide-react';
import { useCurrentMetrics } from '../../../hooks/useMetrics';
import { useSupportEmail } from '../../../hooks/useDeploymentMode';
import { useProjectRole } from '../../../hooks/useProjectRole';
import { useProjectRead } from '../../../hooks/useProjectGate';
import { useDeprovisionDatabase, useListBackups, usePauseProject, useResumeProject } from '../../../hooks/useProvisioning';
import { stoppedPartWay } from '../../../utils/pausedSentence';
import { projectOperationMessage } from '../../../hooks/projectFollow';
import { useTiers } from '../../../api/tiers';
import { useClusterSettings } from '../../../api/clusterSettings';
import { budgetRefusal } from '../../../api/planBudget';
import type { BackupInfo, DatabaseInstance, DatabaseMetrics } from '../../../types';
import { DangerZone } from '../../../pages/SettingsPage';
import { DeleteDatabaseModal } from '../../containers/DeleteDatabaseModal';
import { isDeletionProtected } from '../../../utils/deletionProtection';
import { databaseSize } from '../../../utils/databaseSize';
import { ConfirmModal } from '../../ui/ConfirmModal';
import { formatWhen } from '../../containers/appCopy';
import { ToneBadge } from '../../containers/ContainerBits';
import { databaseServiceStatus } from '../serviceStatus';
import { panelSearch } from './panelState';
import { card, Fact } from './sections';
import { formatInstant } from '../../../utils/instant';
import { addCreditText } from '../../../utils/support';
import { RetryFailedCard } from './RetryFailedCard';
import { connectionsOf } from './connectionsLabel';

const NOT_AVAILABLE = 'Not available';

function ConnectionsFact({ metrics }: { readonly metrics: DatabaseMetrics | undefined }) {
  const { value, reason } = connectionsOf(metrics, NOT_AVAILABLE);
  return reason ? <span title={reason}>{value}</span> : <>{value}</>;
}

function LiveState({ project }: { readonly project: DatabaseInstance }) {
  const { data: metrics, dataUpdatedAt } = useCurrentMetrics(project.projectId);
  const { data: backupList } = useListBackups(project.projectId);
  const backupRead = useProjectRead(project.projectId, 'admin');
  const { data: tiers } = useTiers();
  const tier = tiers?.find((t) => t.tier === project.tier);
  const status = databaseServiceStatus(project);
  const size = metrics ? databaseSize(metrics) : undefined;
  const disk = metrics?.diskUsageGB == null ? undefined : `${metrics.diskUsageGB} GB`;
  const compute = tier ? `${tier.cpu} vCPU · ${tier.memory}` : NOT_AVAILABLE;
  const newest = latestBackup(backupList?.backups);
  return (
    <section aria-labelledby="db-live-state" className={card}>
      <div className="flex flex-wrap items-baseline justify-between gap-2">
        <h3 id="db-live-state" className="text-sm font-semibold text-text-primary">Live state</h3>
        {dataUpdatedAt > 0 && <p className="text-xs text-text-tertiary">Read from the running database, checked {formatInstant(dataUpdatedAt, 'time')}</p>}
      </div>
      <dl className="grid grid-cols-2 gap-3 sm:grid-cols-3">
        <Fact label="Status"><ToneBadge {...status} /></Fact>
        <Fact label="Version">{project.postgresVersion ?? project.mysqlVersion ?? NOT_AVAILABLE}</Fact>
        <Fact label="Size">{size ?? disk ?? NOT_AVAILABLE}</Fact>
        <Fact label="Connections"><ConnectionsFact metrics={metrics} /></Fact>
        <Fact label="Last backup">{lastBackupFact(backupRead.blocked, backupList !== undefined, newest)}</Fact>
        <Fact label="Compute">{compute}</Fact>
      </dl>
      {project.currentStage === 'FAILED' && (
        <div className="space-y-1">
          {(project.failureReason || project.failureKind) && <ProvisionFailure reason={project.failureReason} kind={project.failureKind} message={project.failureMessage} className="break-words text-xs text-red-400" />}
          <SupportLink lead="Need help with this?" />
        </div>
      )}
    </section>
  );
}

function latestBackup(backups: readonly BackupInfo[] | undefined): BackupInfo | undefined {
  if (!Array.isArray(backups)) return undefined;
  return backups.filter((b) => !b.restoreCopy).sort((a, b) => b.timestamp.localeCompare(a.timestamp))[0];
}

// "None yet" is a statement about the list, so it is made only once the list was read.
function lastBackupFact(blocked: boolean, listed: boolean, newest: BackupInfo | undefined): string {
  if (blocked) return 'Admins only';
  if (newest) return formatWhen(newest.timestamp);
  return listed ? 'None yet' : NOT_AVAILABLE;
}

const BACKUP_LABEL: Record<string, string> = { COMPLETED: 'Succeeded', FAILED: 'Failed', IN_PROGRESS: 'In progress', RUNNING: 'In progress' };

function LastBackup({ projectId }: { readonly projectId: string }) {
  const [params] = useSearchParams();
  const { data, isError } = useListBackups(projectId);
  const newest = latestBackup(data?.backups);
  const none = isError ? 'The backups cannot be read just now. ' : 'No backup has run yet. ';
  const read = useProjectRead(projectId, 'admin');
  if (read.blocked) return null;
  const all = { pathname: '.', search: panelSearch(params, { kind: 'database' }, 'backups').toString() };
  return (
    <section aria-labelledby="db-last-backup" className={card}>
      <h3 id="db-last-backup" className="text-sm font-semibold text-text-primary">Last backup</h3>
      <p className="text-sm text-text-secondary">
        {newest ? `${BACKUP_LABEL[newest.status] ?? newest.status} · ${formatWhen(newest.timestamp)}. ` : none}
        <Link to={all} className="text-purple-400 hover:underline">See all backups</Link>
      </p>
    </section>
  );
}

const GOES_DOWN = [
  'Every connection to the database',
  'The GraphQL and REST API',
  'Apps in this project that use DATABASE_URL will fail until you resume',
  'Scheduled backups cannot run while paused',
];
const STAYS = ['All data and existing backups', 'Your keys, users and settings', 'Other services in the project'];

function List({ title, items }: { readonly title: string; readonly items: readonly string[] }) {
  return (
    <div>
      <h4 className="text-xs font-semibold uppercase tracking-wide text-text-tertiary">{title}</h4>
      <ul className="mt-1 list-disc space-y-0.5 pl-5 text-sm text-text-secondary">
        {items.map((item) => <li key={item}>{item}</li>)}
      </ul>
    </div>
  );
}

function PauseCard({ project }: { readonly project: DatabaseInstance }) {
  const { canAdmin, isLoading } = useProjectRole(project.projectId);
  const pause = usePauseProject();
  const resume = useResumeProject();
  const { data: tiers } = useTiers();
  const autoPauseDays = tiers?.find((t) => t.tier === project.tier)?.autoPauseAfterDays ?? 0;
  const stopped = stoppedPartWay(project);
  const paused = project.status === 'PAUSED' || stopped !== undefined;
  const busy = pause.isPending || resume.isPending;
  const failure = pause.error ?? resume.error;
  const refusal = budgetRefusal(resume.error);
  const fitsAfterPauses = refusal?.creditExhausted === true && refusal.fitsCeilingAlone;
  const supportEmail = useSupportEmail();
  const pausedForCredit = paused && project.pauseReason === 'credits';
  const settled = paused || project.status === 'ACTIVE';
  const [asking, setAsking] = useState(false);
  const run = () => (paused ? resume.mutate(project.projectId) : setAsking(true));
  const confirmPause = () => { setAsking(false); pause.mutate({ projectId: project.projectId }); };
  const idleIcon = paused ? PlayCircle : PauseCircle;
  const Icon = busy ? Loader2 : idleIcon;
  return (
    <section aria-labelledby="db-pause" className={card}>
      <h3 id="db-pause" className="text-sm font-semibold text-text-primary">{paused ? 'Resume this database' : 'Pause this database'}</h3>
      <p className="text-sm text-text-secondary">
        {stopped ?? (paused
          ? 'The database is stopped. Your data and backups are kept. Resuming starts it again, which can take a few minutes.'
          : 'Pausing stops the database to save credits. A backup is taken first, and your data and backups are kept. Resuming takes a few minutes.')}
      </p>
      {!paused && (
        <div className="grid gap-4 sm:grid-cols-2">
          <List title="What goes down" items={GOES_DOWN} />
          <List title="What stays" items={STAYS} />
        </div>
      )}
      {pausedForCredit && (
        <p className="text-sm text-amber-400">Paused because your credit is used up. It starts again by itself when credit is added. {addCreditText(supportEmail)}</p>
      )}
      {failure != null && (
        <p role="alert" className="break-words text-xs text-red-400">
          {projectOperationMessage(failure, 'The database could not be changed')}
          {fitsAfterPauses && (
            <>
              {' '}This database fits your free allowance once other services are paused. {addCreditText(supportEmail)}{' '}
              <Link to="/usage" className="underline">Usage &amp; credits</Link>
            </>
          )}
        </p>
      )}
      {busy && <output className="block text-xs text-text-secondary">{paused ? 'Resuming: starting the database.' : 'Pausing: taking a backup, then stopping the database.'} This can take a few minutes.</output>}
      <button
        type="button"
        onClick={run}
        disabled={!canAdmin || busy || !settled}
        className="inline-flex items-center gap-2 rounded-lg bg-amber-500 px-4 py-2 text-sm font-medium text-gray-900 hover:bg-amber-600 disabled:cursor-not-allowed disabled:opacity-50"
      >
        <Icon className={busy ? 'h-4 w-4 animate-spin' : 'h-4 w-4'} aria-hidden="true" /> {paused ? 'Resume database' : 'Pause database'}
      </button>
      <ConfirmModal
        open={asking}
        onClose={() => setAsking(false)}
        onConfirm={confirmPause}
        title="Pause this database?"
        message="Connections and the API stop until you resume. A backup is taken first and your data is kept."
        confirmLabel="Yes, pause"
      />
      {!canAdmin && !isLoading && <p className="text-xs text-text-tertiary">Only an admin of this organization can do this. Ask an admin.</p>}
      {autoPauseDays > 0 && (
        <p className="text-xs text-text-tertiary">On this plan a database with no activity for {autoPauseDays} days is paused automatically.</p>
      )}
    </section>
  );
}

function Danger({ project }: { readonly project: DatabaseInstance }) {
  const navigate = useNavigate();
  const { canAdmin } = useProjectRole(project.projectId);
  const deprovision = useDeprovisionDatabase();
  const [confirming, setConfirming] = useState(false);
  if (!canAdmin) return <p className="text-xs text-text-tertiary">Only an admin of this organization can delete this project.</p>;
  return (
    <>
      <DangerZone
        project={project}
        protectedFromDeletion={isDeletionProtected(project)}
        onDelete={() => setConfirming(true)}
        deleting={deprovision.isPending}
        deleteError={deprovision.error}
      />
      <DeleteDatabaseModal
        open={confirming}
        project={project}
        onClose={() => setConfirming(false)}
        onConfirm={(told) =>
          deprovision.mutate({ projectId: project.projectId, ...told }, {
            onSuccess: () => navigate('/instances'),
            onError: () => setConfirming(false),
          })
        }
        legacyMessage={`This stops "${project.projectId}" now and permanently deletes it and all associated data after 7 days. An org owner can cancel until then.`}
        loading={deprovision.isPending}
      />
    </>
  );
}

// The project reads Active while its disk cannot grow or its copies fill, so the overview says it.
function ClusterNotices({ project }: { readonly project: DatabaseInstance }) {
  // A single host has no cluster to read.
  const readable = project.status === 'ACTIVE' && !project.noDatabase && project.deploymentMode !== 'docker';
  const { data } = useClusterSettings(project.projectId, readable);
  if (data?.copiesFilling) {
    return (
      <div role="status" aria-label="New copies are still filling" className="space-y-1 rounded-lg border border-amber-500/40 bg-amber-500/10 p-4 text-sm text-text-primary">
        <p className="font-semibold">New copies are still filling</p>
        <p>Until the new copies are full, they do not yet protect your newest writes.</p>
      </div>
    );
  }
  if (!data?.diskGrowFailed) return null;
  return (
    <div role="alert" className="space-y-1 rounded-lg border border-red-500/40 bg-red-500/10 p-4 text-sm text-text-primary">
      <p className="font-semibold">The disk could not be made bigger</p>
      <p>We could not add the extra space yet. The database may be unavailable until we can. It keeps trying.</p>
      <SupportLink lead="Need help with this?" />
    </div>
  );
}

export function DbOverviewTab({ project }: { readonly project: DatabaseInstance }) {
  return (
    <div className="space-y-5">
      <nav aria-label="Database tools" className="flex flex-wrap gap-2">
        <Link to={`/project/${project.projectId}/sql`} className="btn">Open SQL editor</Link>
        <Link to={`/project/${project.projectId}/schema`} className="btn">Schema</Link>
      </nav>
      <ClusterNotices project={project} />
      <LiveState project={project} />
      <RetryFailedCard project={project} />
      <LastBackup projectId={project.projectId} />
      <PauseCard project={project} />
      <Danger project={project} />
    </div>
  );
}
