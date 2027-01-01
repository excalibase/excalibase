import { DELETION_CONTINUES, deletionUnfinished, pausedSentence, stoppedPartWay } from '../utils/pausedSentence';
import { failureHeadline } from '../utils/stageLabels';
import { ProvisionFailure } from '../components/shared/ProvisionFailure';
import { Link, useNavigate, useParams } from 'react-router-dom';
import { useQuery } from '@tanstack/react-query';
import { Loader2, Server, Database, Shield, Clock, Trash2, Check, AlertTriangle, PauseCircle, PlayCircle } from 'lucide-react';
import { useState } from 'react';
import { api } from '../api/client';
import { useCancelDeletion, useDeprovisionDatabase, usePauseProject, useResumeProject, useSetDeletionProtection } from '../hooks/useProvisioning';
import { RestoreNotice } from '../components/RestoreNotice';
import { useKnownSiblings } from '../api/projectDatabases';
import { DeleteDatabaseModal } from '../components/containers/DeleteDatabaseModal';
import { ConnectionStrings } from '../components/ConnectionStrings';
import { ConnectSnippets } from '../components/ConnectSnippets';
import { MinorUpgradeCard } from '../components/MinorUpgradeCard';
import { MajorUpgradeCard } from '../components/MajorUpgradeCard';
import { useFeatures } from '../hooks/useDeploymentMode';
import { MaintenanceCard } from '../components/MaintenanceCard';
import { ClusterSettingsCard } from '../components/ClusterSettingsCard';
import { PublicPortCard } from '../components/PublicPortCard';
import { ReadReplicasCard } from '../components/ReadReplicasCard';
import { ReadAddressCard } from '../components/ReadAddressCard';
import { AppNetworkSection } from '../components/AppNetworkCard';
import { CorsOriginsCard } from '../components/CorsOriginsCard';
import { SharedVariablesSection } from '../components/SharedVariablesCard';
import { useProjectEndpoint } from '../api/projectEndpoint';
import type { DatabaseInstance } from '../types';
import { DELETION_PROTECTED_REASON, isDeletionProtected } from '../utils/deletionProtection';
import { serverErrorMessage } from '../utils/serverError';
import { engineLabel, hasMaintenanceWindow, isMySQLProject, MYSQL_USERS_NOT_KEPT } from '../utils/engine';
import { describeBackupSchedule } from '../utils/backupSchedule';
import { projectOperationMessage } from '../hooks/projectFollow';
import { PageHeader } from '../components/ui/v2/PageParts';
import { formatInstant } from '../utils/instant';
import { useOrgAccess } from '../hooks/useOrgAccess';
import { useAuthStore } from '../stores/auth-store';
import { RoleGate } from '../components/shared/RoleGate';
import { countOf } from '../utils/plural';

interface RollbackResult {
  name: string;
  ok: boolean;
  error?: string;
}

function projectInfo(project: DatabaseInstance) {
  return [
    { icon: Server, label: 'Display Name', value: project.projectName || '-' },
    { icon: Database, label: 'Database Type', value: engineLabel(project) },
    { icon: Shield, label: 'Tier', value: project.tier },
    isMySQLProject(project)
      ? { icon: Database, label: 'MySQL Version', value: project.mysqlVersion || '-' }
      : { icon: Database, label: 'PostgreSQL Version', value: project.postgresVersion || '-' },
    { icon: Database, label: 'Database Name', value: project.databaseName || '-' },
    { icon: Clock, label: 'Created', value: project.createdAt ? formatInstant(project.createdAt) : '-' },
    { icon: Clock, label: 'Updated', value: project.updatedAt ? formatInstant(project.updatedAt) : '-' },
  ];
}

export function SettingsPage() {
  const { projectId } = useParams<{ projectId: string }>();
  const navigate = useNavigate();
  const [showDelete, setShowDelete] = useState(false);
  const deprovision = useDeprovisionDatabase();
  const { maintenanceupdates } = useFeatures();
  const { data: project, isLoading, error: loadError } = useQuery({
    queryKey: ['project', projectId],
    queryFn: async () => {
      const res = await api.get<DatabaseInstance>(`/provision/${projectId}`);
      return res.data;
    },
    enabled: !!projectId,
  });
  // The public host, port, TLS posture and cluster CA all come from the
  // control plane. A failed read leaves this undefined, and the connection
  // card falls back to the in-cluster details rather than guessing. A project
  // without a database has no endpoint to read.
  const endpoint = useProjectEndpoint(project && !project.noDatabase ? projectId : undefined);

  if (loadError && !project) {
    return (
      <p data-testid="settings-load-error" role="alert" className="py-16 text-center text-sm text-red-400">
        {serverErrorMessage(loadError, 'The project could not be loaded')}
      </p>
    );
  }
  if (isLoading || !project) {
    return <div className="flex justify-center py-16"><Loader2 className="w-8 h-8 animate-spin text-purple-400" /></div>;
  }

  // A major that can carry DocumentDB says nothing about whether this project
  // was created with it; only the project record does.
  const documentDb = project.documentDb === true;
  const protectedFromDeletion = isDeletionProtected(project);

  const info = projectInfo(project);
  const noDatabase = project.noDatabase === true;
  // MySQL (ADR 0041) has its lifecycle here; the API, connection and cluster
  // cards are Postgres ones.
  const postgres = !noDatabase && !isMySQLProject(project);


  return (
    <div data-testid="settings-page">
      <div className="mb-6"><PageHeader title="Settings" description="Connection, backups, upgrades and deleting this project." /></div>

      {project.status === 'FAILED' && <ProvisionFailedBanner project={project} />}
      <RestoreNotice project={project} />

      {noDatabase && (
        <div className="rounded-lg border border-border-primary bg-surface-card p-4 mb-8" data-testid="settings-no-database">
          <p className="text-sm text-text-secondary">
            This project has no database, so it has no connection details, public port, backups or database
            settings.{' '}
            {project.canAddDatabase && (
              <Link to={`/project/${project.projectId}/database/add`} className="text-purple-400 hover:underline">
                Add a database
              </Link>
            )}
          </p>
        </div>
      )}

      {postgres && (<>
      <div className="rounded-lg border border-border-primary bg-surface-card p-4 mb-8" data-testid="connect-section">
        <h4 className="text-sm font-medium text-text-primary mb-3">Connect to your project</h4>
        <ConnectSnippets projectId={project.projectId} />
      </div>

      <div className="mb-8">
        <ConnectionStrings projectId={project.projectId} documentDb={documentDb} endpoint={endpoint.data} />
      </div>

      <div className="mb-8">
        <PublicPortCard projectId={project.projectId} status={project.status} />
      </div>
      <div className="mb-8 empty:hidden">
        <ReadAddressCard projectId={project.projectId} status={project.status} />
      </div>
      <div className="mb-8 empty:hidden">
        <ReadReplicasCard projectId={project.projectId} />
      </div>
      </>)}

      {!noDatabase && isMySQLProject(project) && (<>
        <div className="mb-8">
          <ConnectionStrings projectId={project.projectId} documentDb={false} endpoint={endpoint.data} />
        </div>
        <div className="mb-8">
          <PublicPortCard projectId={project.projectId} status={project.status} />
        </div>
        <div className="mb-8 empty:hidden">
          <ReadAddressCard projectId={project.projectId} status={project.status} />
        </div>
      </>)}

      <AppNetworkSection projectId={project.projectId} status={project.status} />

      <SharedVariablesSection projectId={project.projectId} />

      <div className="mb-8">
        <CorsOriginsCard projectId={project.projectId} />
      </div>

      <div className="rounded-lg border border-border-primary bg-surface-card overflow-hidden mb-8">
        {info.map(({ icon: Icon, label, value }) => (
          <div key={label} className="flex items-center gap-3 px-4 py-3 border-b border-border-primary last:border-0">
            <Icon className="w-4 h-4 text-text-tertiary flex-shrink-0" />
            <span className="text-sm text-text-secondary w-36">{label}</span>
            <span className="text-sm text-text-primary font-medium">{value}</span>
          </div>
        ))}
      </div>

      {!noDatabase && (<>
      <div className="rounded-lg border border-border-primary bg-surface-card p-4 mb-8" data-testid="backup-config-card">
        <h4 className="text-sm font-medium text-text-primary mb-2">Backup Configuration</h4>
        <div className="grid grid-cols-1 gap-4 text-sm sm:grid-cols-3">
          <div>
            <span className="text-text-tertiary block text-xs">Enabled</span>
            <span className="text-text-primary">{project.backupEnabled ? 'Yes' : 'No'}</span>
          </div>
          <div>
            <span className="text-text-tertiary block text-xs">Schedule</span>
            <span className="text-text-primary text-xs">{project.backupSchedule ? describeBackupSchedule(project.backupSchedule) : '-'}</span>
          </div>
          <div>
            <span className="text-text-tertiary block text-xs">Retention</span>
            <span className="text-text-primary">{project.backupRetentionDays ? countOf(project.backupRetentionDays, 'day') : '-'}</span>
          </div>
        </div>
      </div>

      <div className="mb-8">
        <MinorUpgradeCard project={project} />
      </div>

      {maintenanceupdates && postgres && hasMaintenanceWindow(project) && (
      <div className="mb-8">
        <MaintenanceCard project={project} />
      </div>
      )}

      <div className="mb-8">
        <MajorUpgradeCard project={project} />
      </div>

      {postgres && (
      <div className="mb-8">
        <ClusterSettingsCard project={project} />
      </div>
      )}

      <LifecycleSection project={project} />
      </>)}

      <DangerZone
        project={project}
        protectedFromDeletion={protectedFromDeletion}
        onDelete={() => setShowDelete(true)}
        deleting={deprovision.isPending}
        deleteError={deprovision.error}
      />

      <DeleteDatabaseModal
        open={showDelete}
        project={project}
        onClose={() => setShowDelete(false)}
        onConfirm={(told) => {
          if (projectId) deprovision.mutate({ projectId, ...told }, {
            onSuccess: () => navigate('/instances'),
            onError: () => setShowDelete(false),
          });
        }}
        legacyMessage={`This stops "${projectId}" now and permanently deletes it and all associated data after 7 days. An org owner can cancel until then.`}
        loading={deprovision.isPending}
      />
    </div>
  );
}

// Pause and resume; the pre-pause backup runs on the server.
function LifecycleSection({ project }: { readonly project: DatabaseInstance }) {
  const pauseProject = usePauseProject();
  const resumeProject = useResumeProject();
  const failure = pauseProject.error ?? resumeProject.error;
  const stopped = stoppedPartWay(project);
  return (
    <div className="rounded-lg border border-border-primary bg-surface-card p-4" data-testid="lifecycle-section">
      <h4 className="text-sm font-medium text-text-primary mb-2">Lifecycle</h4>
      {(pauseProject.isPending || resumeProject.isPending) && (
        <p className="text-xs text-text-secondary mb-3" data-testid="lifecycle-pending" role="status">
          {pauseProject.isPending
            ? 'Pausing: taking a backup, then stopping the database. This can take a few minutes.'
            : 'Resuming: starting the database. This can take a few minutes.'}
        </p>
      )}
      {failure && (
        <p className="text-xs text-red-400 mb-3 break-words" data-testid="lifecycle-error" role="alert">
          {projectOperationMessage(failure, 'The project could not be changed')}
        </p>
      )}
      {project.status === 'PAUSED' || stopped !== undefined ? (
        <>
          <p className="text-xs text-text-secondary mb-3">
            {stopped ?? pausedSentence(project)}
            {project.lastActiveAt && (
              <> Last active: {formatInstant(project.lastActiveAt)}.</>
            )}
          </p>
          <button
            onClick={() => resumeProject.mutate(project.projectId)}
            disabled={resumeProject.isPending}
            className="flex items-center gap-2 px-4 py-2 bg-green-500 hover:bg-green-600 text-gray-900 text-sm font-medium rounded-lg transition-colors disabled:opacity-50"
            data-testid="resume-project-btn"
          >
            {resumeProject.isPending ? <Loader2 className="w-4 h-4 animate-spin" /> : <PlayCircle className="w-4 h-4" />}
            Resume Project
          </button>
        </>
      ) : (
        <>
          <p className="text-xs text-text-secondary mb-3">
            Pause stops the database workload after taking a backup. Data persists; you can Resume anytime.
          </p>
          <button
            onClick={() => pauseProject.mutate({ projectId: project.projectId })}
            disabled={pauseProject.isPending || project.status !== 'ACTIVE'}
            className="flex items-center gap-2 px-4 py-2 bg-amber-500 hover:bg-amber-600 text-gray-900 text-sm font-medium rounded-lg transition-colors disabled:opacity-50"
            data-testid="pause-project-btn"
          >
            {pauseProject.isPending ? <Loader2 className="w-4 h-4 animate-spin" /> : <PauseCircle className="w-4 h-4" />}
            Pause Project
          </button>
        </>
      )}
    </div>
  );
}

type CancelDeletion = ReturnType<typeof useCancelDeletion>;

function DeletionScheduled({ project, cancelDeletion }: Readonly<{ project: DatabaseInstance; cancelDeletion: CancelDeletion }>) {
  return (
    <div data-testid="deletion-scheduled">
      <p className="text-xs text-text-secondary mb-3">
        This project is scheduled for deletion on{' '}
        {project.deletionDueAt ? formatInstant(project.deletionDueAt) : 'its due date'}.{' '}
        {project.noDatabase === true
          ? 'Its containers are stopped and its files kept until then. An org owner can cancel. Then start the apps that were running with one button.'
          : 'Its database and containers are stopped and its data kept until then. An org owner can cancel; resume the project, then start the apps that were running with one button.'}
      </p>
      {project.deletionHeldBy ? (
        <output className="block text-xs text-amber-400 mb-3 break-words" data-testid="deletion-held-by">
          The deletion is due but waits for {project.deletionHeldBy}: this database runs alongside the
          project&apos;s apps, so it is deleted last. Delete {project.deletionHeldBy} first, or cancel this deletion.
        </output>
      ) : null}
      {cancelDeletion.error != null && (
        <p className="text-xs text-red-400 mb-3 break-words" data-testid="cancel-deletion-error" role="alert">
          {projectOperationMessage(cancelDeletion.error, 'The deletion could not be cancelled; retry the request.')}
        </p>
      )}
      <RoleGate projectId={project.projectId} need="owner" what="cancelling the deletion">
        <button
          onClick={() => cancelDeletion.mutate(project.projectId)}
          disabled={cancelDeletion.isPending}
          className="flex items-center gap-2 px-4 py-2 border border-red-500/40 text-red-400 hover:bg-red-500/10 text-sm font-medium rounded-lg transition-colors disabled:opacity-50"
          data-testid="cancel-deletion-btn"
        >
          <Shield className="w-4 h-4" /> Cancel deletion
        </button>
      </RoleGate>
    </div>
  );
}

function graceNote(ofSeveral: ReturnType<typeof useKnownSiblings>, project: DatabaseInstance): string {
  const usersNote = isMySQLProject(project) ? ` ${MYSQL_USERS_NOT_KEPT}` : '';
  if (ofSeveral) {
    return `Deleting stops the database ${ofSeveral.self.name} and takes it offline now, and permanently removes its data 7 days later. The project ${ofSeveral.container.name} and its other databases stay. Until then an org owner can cancel. Kept backups are purged 13 days after that.${usersNote}`;
  }
  if (project.noDatabase === true) {
    return 'Deleting takes its containers offline now and permanently removes the project, with its files, 7 days later. Until then an org owner can cancel.';
  }
  return `Deleting stops this project and takes its containers offline now, and permanently removes its data 7 days later. Until then an org owner can cancel. Kept backups are purged 13 days after that.${usersNote}`;
}

// Why a control is off for someone whose role or policies do not allow it.
const NOT_ALLOWED = 'Your role in this organization does not allow this.';

interface DangerZoneProps {
  readonly project: DatabaseInstance;
  readonly protectedFromDeletion: boolean;
  readonly onDelete: () => void;
  readonly deleting: boolean;
  readonly deleteError: unknown;
}

// Deletion protection, deletion and its 7-day grace.
export function DangerZone({ project, protectedFromDeletion, onDelete, deleting, deleteError }: DangerZoneProps) {
  const { can } = useOrgAccess(project.orgId);
  const platformAdmin = useAuthStore((s) => s.user?.role === 'platform_admin');
  // The server's own answer for this person; the API still refuses what it refuses.
  const mayDelete = platformAdmin || can('project:Delete');
  const mayProtect = platformAdmin || can('project:SetDeletionProtection');
  const setProtection = useSetDeletionProtection();
  const cancelDeletion = useCancelDeletion();
  const siblings = useKnownSiblings(project.projectId);
  // Of several databases in a project, this deletes one: the page names it and says the rest stays (EXC-946).
  const ofSeveral = siblings !== undefined && siblings.others.length > 0 ? siblings : undefined;
  return (
    <div className="rounded-lg border border-red-500/30 bg-red-500/5 p-4">
      <h4 className="text-sm font-medium text-red-400 mb-2">Danger Zone</h4>
      {deleting && (
        <p className="text-xs text-text-secondary mb-3" data-testid="delete-pending" role="status">
          Stopping the project for deletion: taking a backup, then stopping the database. This can take a few minutes.
        </p>
      )}
      {deletionUnfinished(project) && !deleting && (
        <p className="text-xs text-text-secondary mb-3" data-testid="deletion-continues" role="status">{DELETION_CONTINUES}</p>
      )}
      {deleteError != null && !deleting && !deletionUnfinished(project) && (
        <p className="text-xs text-red-400 mb-3 break-words" data-testid="delete-error" role="alert">
          The project was not scheduled for deletion: {projectOperationMessage(deleteError, 'the request was refused')}
        </p>
      )}
      {project.status === 'PENDING_DELETION' ? (
        <DeletionScheduled project={project} cancelDeletion={cancelDeletion} />
      ) : deletionUnfinished(project) ? null : (
        <>
          <p className="text-xs text-text-secondary mb-3" data-testid="deletion-grace-note">
            {graceNote(ofSeveral, project)}
          </p>
          <p className="text-xs text-text-secondary mb-3" data-testid="deletion-protection-state">
            {protectedFromDeletion
              ? DELETION_PROTECTED_REASON
              : 'Deletion protection is off. Any org admin can delete this project.'}
          </p>
          {setProtection.error != null && (
            <p className="text-xs text-red-400 mb-3 break-words" data-testid="deletion-protection-error" role="alert">
              {serverErrorMessage(setProtection.error, 'Deletion protection was not changed')}
            </p>
          )}
          <div className="flex gap-2">
            <button
              onClick={() => setProtection.mutate({ projectId: project.projectId, enabled: !protectedFromDeletion })}
              disabled={setProtection.isPending || !mayProtect}
              title={mayProtect ? undefined : NOT_ALLOWED}
              className="flex items-center gap-2 px-4 py-2 border border-red-500/40 text-red-400 hover:bg-red-500/10 text-sm font-medium rounded-lg transition-colors disabled:opacity-50"
              data-testid="deletion-protection-btn"
            >
              <Shield className="w-4 h-4" />
              {protectedFromDeletion ? 'Turn off deletion protection' : 'Turn on deletion protection'}
            </button>
            <button
              onClick={onDelete}
              disabled={protectedFromDeletion || !mayDelete}
              title={mayDelete ? undefined : NOT_ALLOWED}
              className="flex items-center gap-2 px-4 py-2 bg-red-600 hover:bg-red-700 text-white text-sm font-medium rounded-lg transition-colors disabled:opacity-50 disabled:cursor-not-allowed"
              data-testid="delete-project-btn"
            >
              <Trash2 className="w-4 h-4" /> {ofSeveral ? `Delete database ${ofSeveral.self.name}` : 'Delete Project'}
            </button>
          </div>
        </>
      )}
    </div>
  );
}

// parseRollbackLog safely decodes the JSON rollback log; a malformed/absent log
// renders no rollback section rather than throwing.
function parseRollbackLog(log?: string): RollbackResult[] {
  if (!log) return [];
  try {
    return JSON.parse(log) as RollbackResult[];
  } catch {
    return [];
  }
}

// ProvisionFailedBanner renders the failure stage/reason and optional rollback
// log for a FAILED project. Extracted from SettingsPage to keep that component
// flat (the nested failure/rollback conditionals dominated its complexity).
function ProvisionFailedBanner({ project }: { readonly project: DatabaseInstance }) {
  const rollbackResults = parseRollbackLog(project.rollbackLog);
  return (
    <div className="rounded-lg border border-red-500/40 bg-red-500/5 p-4 mb-6">
      <div className="flex items-start gap-3">
        <AlertTriangle className="w-5 h-5 text-red-400 flex-shrink-0 mt-0.5" />
        <div className="flex-1 min-w-0">
          <div className="text-sm font-medium text-red-400 mb-1">
            {failureHeadline(project.failureStage ?? project.currentStage)}
          </div>
          <ProvisionFailure reason={project.failureReason} kind={project.failureKind} message={project.failureMessage} detail={rollbackResults.length > 0 ? <RollbackLog results={rollbackResults} /> : undefined} />
        </div>
      </div>
    </div>
  );
}

function RollbackLog({ results }: { readonly results: RollbackResult[] }) {
  return (
    <div className="mt-2">
      <p className="text-xs text-text-tertiary">
        Rollback log ({results.length} action{results.length === 1 ? '' : 's'})
      </p>
      <ul className="mt-2 space-y-1">
        {results.map((r, i) => (
          <li key={`${r.name}-${i}`} className="text-xs font-mono flex items-center gap-2">
            {r.ok ? (
              <Check className="w-3 h-3 text-green-400 flex-shrink-0" />
            ) : (
              <AlertTriangle className="w-3 h-3 text-red-400 flex-shrink-0" />
            )}
            <span className={r.ok ? 'text-text-secondary' : 'text-red-400'}>
              {r.name}{r.error ? `: ${r.error}` : ''}
            </span>
          </li>
        ))}
      </ul>
    </div>
  );
}
