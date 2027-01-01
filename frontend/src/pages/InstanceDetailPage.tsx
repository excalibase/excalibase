import { backupName, shownBackupId } from '../utils/backupName';
import { useState } from 'react';
import { serverErrorMessage } from '../utils/serverError';
import { useParams } from 'react-router-dom';
import { useInstance, useListBackups, useTriggerBackup, useLogs } from '../hooks/useProvisioning';
import { useCurrentMetrics } from '../hooks/useMetrics';
import { StatusBadge } from '../components/shared/StatusBadge';
import { MetricCard } from '../components/shared/MetricCard';
import { CredentialsViewer } from '../components/CredentialsViewer';
import { Button } from '../components/Button';
import { Cpu, Database, HardDrive, Users, Loader2, RefreshCw, Archive, FileText } from 'lucide-react';
import { formatBytes } from '../utils/formatBytes';
import { describeBackupSchedule } from '../utils/backupSchedule';
import { useProjectEndpoint } from '../api/projectEndpoint';
import { NOT_REACHABLE, publicTarget } from '../components/ConnectionParts';
import { formatInstant } from '../utils/instant';
import { DatabaseOverviewHeader, ProvisioningSection } from '../components/shared/DatabaseOverviewHeader';
import { PAGE_CONTAINER_CLASS } from '../components/ui/v2/pageStyles';
import { RoleGate } from '../components/shared/RoleGate';

type Tab = 'overview' | 'credentials' | 'backups' | 'logs';

const NOT_AVAILABLE = 'Not available';

// The tab bar scrolls sideways on a phone, so its rule sits on a wrapper and the scroller overlaps it by 1px (-mb-px),
// which keeps the active tab's underline on the rule.
const TAB_BAR = {
  wrapper: 'border-b border-border-primary',
  bar: 'flex overflow-x-auto overflow-y-hidden px-4 -mb-px',
  tab: 'flex-shrink-0',
};

function usage(value: number | null | undefined, format: (amount: number) => string): string {
  return value == null ? NOT_AVAILABLE : format(value);
}

function optional(value: number | null | undefined, format: (amount: number) => string): string | undefined {
  return value == null ? undefined : format(value);
}

export function InstanceDetailPage() {
  const { projectId } = useParams<{ projectId: string }>();
  const [tab, setTab] = useState<Tab>('overview');

  const { data: instance, isLoading } = useInstance(projectId!);
  const { data: endpoint } = useProjectEndpoint(projectId);
  const { data: metrics } = useCurrentMetrics(projectId!);
  const { data: backupData, refetch: refetchBackups } = useListBackups(projectId!);
  const backups = Array.isArray(backupData?.backups) ? backupData.backups : [];
  const { data: logs, error: logsError } = useLogs(projectId!, 200, { since: '7d' });
  const triggerBackup = useTriggerBackup();

  const external = publicTarget(endpoint);
  const publicAddress = external ? `${external.host}:${external.port}` : null;

  if (isLoading || !instance) {
    return (
      <div className="flex items-center justify-center py-24">
        <Loader2 className="w-8 h-8 animate-spin text-accent-primary-hover" />
      </div>
    );
  }

  return (
    <div className={PAGE_CONTAINER_CLASS}>
      <DatabaseOverviewHeader instance={instance} />

      {/* Stage timeline */}
      <ProvisioningSection instance={instance} />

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
        {/* The tab bar scrolls sideways on a phone; its rule sits on the wrapper so the active underline is not clipped. */}
        <div className={TAB_BAR.wrapper}>
        <div data-testid="instance-tabs" className={TAB_BAR.bar}>
          {(['overview', 'credentials', 'backups', 'logs'] as Tab[]).map((t) => (
            <button
              key={t}
              onClick={() => setTab(t)}
              className={`${TAB_BAR.tab} px-4 py-3 text-sm font-medium capitalize border-b-2 transition-colors ${
                tab === t
                  ? 'border-accent-primary text-purple-400'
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
                  <p className="text-text-primary font-medium break-words">{value}</p>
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
                <RoleGate projectId={projectId!} need="admin" what="taking a backup">
                  <Button
                    size="sm"
                    variant="secondary"
                    disabled={triggerBackup.isPending}
                    onClick={() => triggerBackup.mutate(projectId!, { onSuccess: () => refetchBackups() })}
                  >
                    <RefreshCw className="w-4 h-4 mr-1.5" />
                    Trigger Backup
                  </Button>
                </RoleGate>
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
                        <td className="py-3 font-mono text-xs text-text-primary">{shownBackupId(b.id) ?? backupName(b.id, b.timestamp)}</td>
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
