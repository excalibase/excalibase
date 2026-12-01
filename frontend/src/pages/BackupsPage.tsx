import { describeBackupSchedule } from '../utils/backupSchedule';
import { useState } from 'react';
import { useInstance, useListBackups, useTriggerBackup } from '../hooks/useProvisioning';
import { isMySQLProject } from '../utils/engine';
import { useRouteProjectId } from '../hooks/useRouteProjectId';
import { StatusBadge } from '../components/shared/StatusBadge';
import { Button } from '../components/Button';
import { RestoreForm } from '../components/backups/RestoreForm';
import { CopyDatabaseForm } from '../components/backups/CopyDatabaseForm';
import { useFeatureEnabled, useStudioV2 } from '../hooks/useDeploymentMode';
import { Archive, Copy, RefreshCw, RotateCcw, type LucideIcon } from 'lucide-react';
import { serverErrorMessage } from '../utils/serverError';
import { formatBytes } from '../utils/formatBytes';
import { backupView } from '../utils/backupView';
import { formatInstant } from '../utils/instant';
import { PageHeader } from '../components/ui/v2/PageParts';

type Tab = 'backups' | 'restore' | 'copy';

function PausedNote({ newestCompleted, isPauseBackup }: { readonly newestCompleted: { id: string } | undefined; readonly isPauseBackup: boolean }) {
  let latest = '';
  if (newestCompleted) latest = isPauseBackup ? `; the pause took a final backup ${newestCompleted.id}` : `; the latest completed backup is ${newestCompleted.id}`;
  return (
    <div data-testid="paused-backups" className="px-4 py-3 rounded-lg text-sm border border-border-primary bg-surface-card text-text-secondary">
      Paused: nightly backups stop while paused{latest}
    </div>
  );
}

// With studio_v2 the table scrolls sideways inside the card on a phone, so no column is cut off.
function BackupHistory({ backups, scrolls }: { readonly backups: ReturnType<typeof backupView>['backups']; readonly scrolls: boolean }) {
  return (
    <div className={scrolls ? 'overflow-x-auto' : undefined} data-testid="backup-history">
      <table className="w-full text-sm">
        <thead>
          <tr className="text-text-tertiary border-b border-border-primary">
            <th className="text-left py-2 font-medium">Backup ID</th>
            <th className="text-left py-2 font-medium">Timestamp</th>
            <th className="text-left py-2 font-medium">Type</th>
            <th className="text-left py-2 font-medium">Size</th>
            <th className="text-left py-2 font-medium">Status</th>
          </tr>
        </thead>
        <tbody>
          {backups.map((b) => (
            <tr key={b.id} className="border-b border-border-primary last:border-0 hover:bg-surface-hover transition-colors">
              <td className="py-3 font-mono text-xs text-text-primary">{b.id}</td>
              <td className="py-3 text-text-secondary">{formatInstant(b.timestamp)}</td>
              <td className="py-3 text-text-tertiary">{b.type ?? 'MANUAL'}</td>
              <td className="py-3 text-text-secondary">{formatBytes(b.sizeBytes ?? 0)}</td>
              <td className="py-3"><StatusBadge status={b.status} /></td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

export function BackupsPage() {
  const projectId = useRouteProjectId();
  const [tab, setTab] = useState<Tab>('backups');

  const { data: backupData, isLoading } = useListBackups(projectId);
  // MySQL restores within its backup window only (ADR 0041).
  const instance = useInstance(projectId).data;
  const mysql = isMySQLProject(instance);
  const paused = instance?.status === 'PAUSED';
  const { backups, newestCompleted, isPauseBackup } = backupView(backupData?.backups, paused, instance?.pauseBackupId);
  const triggerBackup = useTriggerBackup();
  // Copying into a new project ships dark (EXC-667).
  const { enabled: copyOn } = useFeatureEnabled('dbcopy');
  const { enabled: v2 } = useStudioV2();
  const tabs: { key: Tab; label: string; icon: LucideIcon }[] = [
    { key: 'backups', label: 'Backup History', icon: Archive },
    { key: 'restore', label: mysql ? 'Restore' : 'Restore / PITR', icon: RotateCcw },
    ...(copyOn ? [{ key: 'copy' as const, label: 'Copy', icon: Copy }] : []),
  ];
  // A tab whose feature went off falls back to the history.
  const active: Tab = tabs.some((t) => t.key === tab) ? tab : 'backups';
  const [toast, setToast] = useState<{ msg: string; ok: boolean } | null>(null);

  function showToast(msg: string, ok: boolean) {
    setToast({ msg, ok });
    setTimeout(() => setToast(null), 4000);
  }

  return (
    <div className="max-w-5xl mx-auto space-y-6">
      {v2 && <PageHeader title="Backups" description="Scheduled backups, restores to a new project and point-in-time recovery." />}
      {toast && (
        <div className={`px-4 py-2 rounded-lg text-sm font-medium border ${toast.ok ? 'bg-green-900/20 text-green-400 border-green-500/30' : 'bg-red-900/20 text-red-400 border-red-500/30'}`}>
          {toast.msg}
        </div>
      )}

      {paused && <PausedNote newestCompleted={newestCompleted} isPauseBackup={isPauseBackup} />}

      {backupData && (
        <div className={v2 ? 'grid grid-cols-1 gap-4 sm:grid-cols-3' : 'grid grid-cols-3 gap-4'}>
          <div className="bg-surface-card border border-border-primary rounded-xl p-4">
            <p className="text-xs text-text-tertiary mb-1">Backup Status</p>
            <p className={`text-sm font-semibold ${backupData.backupEnabled ? 'text-green-400' : 'text-text-secondary'}`}>
              {backupData.backupEnabled ? 'Enabled' : 'Disabled'}
            </p>
          </div>
          <div className="bg-surface-card border border-border-primary rounded-xl p-4">
            <p className="text-xs text-text-tertiary mb-1">Schedule</p>
            <p className="text-sm font-medium text-text-primary">{describeBackupSchedule(backupData.schedule)}</p>
          </div>
          <div className="bg-surface-card border border-border-primary rounded-xl p-4">
            <p className="text-xs text-text-tertiary mb-1">Retention</p>
            <p className="text-sm font-medium text-text-primary">{backupData.retentionDays == null ? '—' : `${backupData.retentionDays} days`}</p>
          </div>
        </div>
      )}

      <div className="bg-surface-card border border-border-primary rounded-xl overflow-hidden">
        <div className={v2 ? 'flex flex-wrap border-b border-border-primary px-4 gap-1' : 'flex border-b border-border-primary px-4 gap-1'}>
          {tabs.map(({ key, label, icon: Icon }) => (
            <button
              key={key}
              onClick={() => setTab(key)}
              className={`flex items-center gap-2 px-4 py-3 text-sm font-medium border-b-2 -mb-px transition-colors ${active === key ? 'border-accent-primary text-accent-primary' : 'border-transparent text-text-secondary hover:text-text-primary'}`}
            >
              <Icon className="w-4 h-4" />
              {label}
            </button>
          ))}
          {active === 'backups' && (
            <div className="ml-auto flex items-center py-2">
              <Button
                size="sm"
                variant="secondary"
                disabled={!projectId || triggerBackup.isPending}
                onClick={() => triggerBackup.mutate(projectId, {
                  onSuccess: () => showToast('Backup triggered successfully', true),
                  onError: (e: unknown) => showToast(serverErrorMessage(e, 'The backup was not started'), false),
                })}
              >
                <RefreshCw className="w-4 h-4 mr-1.5" /> Trigger Backup
              </Button>
            </div>
          )}
        </div>

        <div className="p-6">
          {active === 'backups' && isLoading && (
            <div className="text-center py-12 text-text-secondary">Loading…</div>
          )}
          {active === 'backups' && !isLoading && backups.length === 0 && (
            <div className="text-center py-12">
              <Archive className="w-12 h-12 mx-auto mb-3 text-text-tertiary" />
              <p className="text-text-secondary">No backups found. Click "Trigger Backup" to create one.</p>
            </div>
          )}
          {active === 'backups' && !isLoading && backups.length > 0 && (
            <BackupHistory backups={backups} scrolls={v2} />
          )}

          {active === 'restore' && (
            <RestoreForm projectId={projectId} engine={mysql ? 'mysql' : undefined} restoreWindow={mysql ? backupData?.restoreWindow : undefined} />
          )}

          {active === 'copy' && (
            <CopyDatabaseForm projectId={projectId} engine={mysql ? 'mysql' : undefined} restoreWindow={mysql ? backupData?.restoreWindow : undefined} />
          )}
        </div>
      </div>
    </div>
  );
}
