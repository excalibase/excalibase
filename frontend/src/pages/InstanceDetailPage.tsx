import { useState } from 'react';
import { serverErrorMessage } from '../utils/serverError';
import { projectOperationMessage } from '../hooks/projectFollow';
import { useParams, useNavigate } from 'react-router-dom';
import { useInstance, useDeprovisionDatabase, useListBackups, useTriggerBackup, useLogs } from '../hooks/useProvisioning';
import { useCurrentMetrics } from '../hooks/useMetrics';
import { useStudioV2 } from '../hooks/useDeploymentMode';
import { StageTimeline } from '../components/shared/StageTimeline';
import { StatusBadge } from '../components/shared/StatusBadge';
import { MetricCard } from '../components/shared/MetricCard';
import { CredentialsViewer } from '../components/CredentialsViewer';
import { Button } from '../components/Button';
import { DELETION_PROTECTED_REASON, isDeletionProtected } from '../utils/deletionProtection';
import { ArrowLeft, Cpu, Database, HardDrive, Users, Loader2, Trash2, RefreshCw, Archive, FileText } from 'lucide-react';
import { formatBytes } from '../utils/formatBytes';
import { engineLabel } from '../utils/engine';
import { describeBackupSchedule } from '../utils/backupSchedule';
import { useProjectEndpoint } from '../api/projectEndpoint';
import { NOT_REACHABLE, publicTarget } from '../components/ConnectionParts';
import { formatInstant } from '../utils/instant';

type Tab = 'overview' | 'credentials' | 'backups' | 'logs';

const NOT_AVAILABLE = 'Not available';

function usage(value: number | null | undefined, format: (amount: number) => string): string {
  return value == null ? NOT_AVAILABLE : format(value);
}

function optional(value: number | null | undefined, format: (amount: number) => string): string | undefined {
  return value == null ? undefined : format(value);
}

export function InstanceDetailPage() {
  const { projectId } = useParams<{ projectId: string }>();
  const navigate = useNavigate();
  const [tab, setTab] = useState<Tab>('overview');
  const { enabled: v2 } = useStudioV2();

  const { data: instance, isLoading } = useInstance(projectId!);
  const { data: endpoint } = useProjectEndpoint(projectId);
  const { data: metrics } = useCurrentMetrics(projectId!);
  const { data: backupData, refetch: refetchBackups } = useListBackups(projectId!);
  const backups = Array.isArray(backupData?.backups) ? backupData.backups : [];
  const { data: logs, error: logsError } = useLogs(projectId!, 200, { since: '7d' });
  const deprovision = useDeprovisionDatabase();
  const triggerBackup = useTriggerBackup();

  const handleDelete = async () => {
    if (confirm(`Delete ${projectId}? It is stopped now and permanently deleted after 7 days; an org owner can cancel until then.`)) {
      try {
        await deprovision.mutateAsync(projectId!);
        navigate('/instances');
      } catch (err) {
        alert(projectOperationMessage(err, `${projectId} was not scheduled for deletion`));
      }
    }
  };

  const external = publicTarget(endpoint);
  const publicAddress = external ? `${external.host}:${external.port}` : null;

  if (isLoading || !instance) {
    return (
      <div className="flex items-center justify-center py-24">
        <Loader2 className="w-8 h-8 animate-spin text-accent-primary" />
      </div>
    );
  }

  return (
    <div className="max-w-6xl mx-auto space-y-6">
      {/* Header */}
      <div className="flex items-start justify-between">
        <div className="flex items-center gap-3">
          <button
            onClick={() => navigate('/instances')}
            className="p-2 rounded-lg text-text-secondary hover:text-text-primary hover:bg-surface-hover transition-colors"
          >
            <ArrowLeft className="w-5 h-5" />
          </button>
          <div>
            <div className="flex items-center gap-3">
              <h2 className="text-xl font-bold text-text-primary">{instance.projectId}</h2>
              <StatusBadge status={instance.status} stage={instance.currentStage} deletionDueAt={instance.deletionDueAt} />
            </div>
            <p className="text-sm text-text-tertiary mt-0.5">
              {engineLabel(instance)} · {instance.tier}
            </p>
          </div>
        </div>
        <div className="flex flex-col items-end gap-1">
          <Button
            variant="danger"
            size="sm"
            onClick={handleDelete}
            disabled={deprovision.isPending || isDeletionProtected(instance)}
            data-testid="deprovision-btn"
          >
            <Trash2 className="w-4 h-4 mr-1.5" />
            Delete project
          </Button>
          {isDeletionProtected(instance) && (
            <p className="text-xs text-text-tertiary max-w-xs text-right">{DELETION_PROTECTED_REASON}</p>
          )}
        </div>
      </div>

      {/* Stage timeline */}
      <div className="bg-surface-card border border-border-primary rounded-xl p-6">
        <h3 className="text-sm font-semibold text-text-primary mb-5">Provisioning Pipeline</h3>
        <StageTimeline currentStage={instance.currentStage} failureReason={instance.failureReason} failureKind={instance.failureKind} />
      </div>

      {/* Live metrics. A figure the platform could not measure says so. */}
      {metrics && (
        <div className="grid grid-cols-2 lg:grid-cols-4 gap-4">
          <MetricCard icon={<Cpu className="w-4 h-4" />}      label="CPU"         value={usage(metrics.cpuUsagePercent, (percent) => `${Math.round(percent)}%`)}    subtitle={optional(metrics.cpuUsageCores, (cores) => `${cores.toFixed(1)} cores`)}  color="text-blue-400" />
          <MetricCard icon={<Database className="w-4 h-4" />}  label="Memory"      value={usage(metrics.memoryUsagePercent, (percent) => `${Math.round(percent)}%`)} subtitle={optional(metrics.memoryUsageMB, (megabytes) => `${megabytes} MB`)}                color="text-purple-400" />
          <MetricCard icon={<HardDrive className="w-4 h-4" />} label="Disk"        value={usage(metrics.diskUsagePercent, (percent) => `${Math.round(percent)}%`)}   subtitle={optional(metrics.diskUsageGB, (gigabytes) => `${gigabytes} GB`)}                  color="text-orange-400" />
          <MetricCard icon={<Users className="w-4 h-4" />}     label="Connections" value={metrics.activeConnections ?? '—'}                                                       subtitle={`/ ${metrics.maxConnections ?? '—'} max`}                                            color="text-green-400" />
        </div>
      )}

      {/* Tabs */}
      <div className="bg-surface-card border border-border-primary rounded-xl">
        {/* With studio_v2 the tab bar scrolls sideways on a phone; its rule sits on the wrapper so the active underline is not clipped. */}
        <div className={v2 ? 'border-b border-border-primary' : undefined}>
        <div data-testid="instance-tabs" className={v2 ? 'flex overflow-x-auto overflow-y-hidden px-4' : 'flex border-b border-border-primary px-4'}>
          {(['overview', 'credentials', 'backups', 'logs'] as Tab[]).map((t) => (
            <button
              key={t}
              onClick={() => setTab(t)}
              className={`${v2 ? 'flex-shrink-0' : '-mb-px'} px-4 py-3 text-sm font-medium capitalize border-b-2 transition-colors ${
                tab === t
                  ? 'border-accent-primary text-accent-primary'
                  : 'border-transparent text-text-secondary hover:text-text-primary'
              }`}
            >
              {t}
            </button>
          ))}
        </div>
        </div>

        <div className="p-6">
          {tab === 'overview' && (
            <div className="grid grid-cols-2 md:grid-cols-3 gap-6 text-sm">
              {[
                ['Connection',    publicAddress ?? NOT_REACHABLE],
                ['Database Name', instance.databaseName ?? '—'],
                ['Backup',        instance.backupEnabled ? describeBackupSchedule(instance.backupSchedule) : 'Disabled'],
                ['Created',       formatInstant(instance.createdAt)],
                ['Updated',       formatInstant(instance.updatedAt)],
              ].map(([label, value]) => (
                <div key={label as string}>
                  <p className="text-text-tertiary mb-1">{label}</p>
                  <p className="text-text-primary font-medium break-all">{value}</p>
                </div>
              ))}
            </div>
          )}

          {tab === 'credentials' && (
            <CredentialsViewer projectId={projectId!} />
          )}

          {tab === 'logs' && (
            <div>
              {logsError != null && (
                <p role="alert" className="text-center py-10 text-red-400 text-sm">
                  {serverErrorMessage(logsError, 'The logs could not be loaded')}
                </p>
              )}
              {logs == null && logsError == null && (
                <div className="text-center py-10 text-text-secondary text-sm">Loading logs…</div>
              )}
              {logs?.trim() === '' && (
                <div className="text-center py-10 text-text-secondary text-sm">
                  <FileText className="w-10 h-10 mx-auto mb-2 text-text-tertiary" />
                  No logs in the last 7 days (the server keeps what your plan allows).
                </div>
              )}
              {logs != null && logs.trim() !== '' && (
                <pre className="bg-bg-primary rounded-lg p-4 text-xs font-mono text-text-secondary overflow-auto max-h-[500px] whitespace-pre-wrap break-all">
                  {logs}
                </pre>
              )}
            </div>
          )}

          {tab === 'backups' && (
            <div className="space-y-4">
              <div className="flex justify-end">
                <Button
                  size="sm"
                  variant="secondary"
                  disabled={triggerBackup.isPending}
                  onClick={() => triggerBackup.mutate(projectId!, { onSuccess: () => refetchBackups() })}
                >
                  <RefreshCw className="w-4 h-4 mr-1.5" />
                  Trigger Backup
                </Button>
              </div>
              {(triggerBackup.isSuccess || triggerBackup.isError) && (
                <p
                  data-testid="backup-trigger-result"
                  role={triggerBackup.isError ? 'alert' : 'status'}
                  className={`text-sm ${triggerBackup.isError ? 'text-red-400' : 'text-text-secondary'}`}
                >
                  {triggerBackup.isError
                    ? serverErrorMessage(triggerBackup.error, 'The backup was not started')
                    : 'Backup started. It appears below once it completes.'}
                </p>
              )}
              {backups.length === 0 ? (
                <div className="text-center py-10">
                  <Archive className="w-10 h-10 mx-auto mb-2 text-text-tertiary" />
                  <p className="text-text-secondary text-sm">No backups yet.</p>
                </div>
              ) : (
                <table className="w-full text-sm">
                  <thead>
                    <tr className="text-text-tertiary border-b border-border-primary">
                      <th className="text-left py-2 font-medium">ID</th>
                      <th className="text-left py-2 font-medium">Timestamp</th>
                      <th className="text-left py-2 font-medium">Size</th>
                      <th className="text-left py-2 font-medium">Status</th>
                    </tr>
                  </thead>
                  <tbody>
                    {backups.map((b) => (
                      <tr key={b.id} className="border-b border-border-primary last:border-0">
                        <td className="py-3 font-mono text-xs text-text-primary">{b.id}</td>
                        <td className="py-3 text-text-secondary">{formatInstant(b.timestamp)}</td>
                        <td className="py-3 text-text-secondary">{formatBytes(b.sizeBytes ?? 0)}</td>
                        <td className="py-3"><StatusBadge status={b.status} /></td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              )}
            </div>
          )}
        </div>
      </div>
    </div>
  );
}
