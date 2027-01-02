import { useState } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { useListBackups, useTriggerBackup, type BackupList } from '../../../hooks/useProvisioning';
import { useProjectRole } from '../../../hooks/useProjectRole';
import { backupView } from '../../../utils/backupView';
import { describeBackupSchedule } from '../../../utils/backupSchedule';
import { formatBytes } from '../../../utils/formatBytes';
import { isMySQLProject } from '../../../utils/engine';
import { serverErrorMessage } from '../../../utils/serverError';
import { isRestoreInterrupted } from '../../../utils/restoreState';
import type { BackupInfo, DatabaseInstance } from '../../../types';
import { StatusBadge } from '../../shared/StatusBadge';
import { RestoreForm } from '../../backups/RestoreForm';
import { CopyDatabaseForm } from '../../backups/CopyDatabaseForm';
import { backupName, shownBackupId } from '../../../utils/backupName';
import { formatWhen } from '../../containers/appCopy';
import { Spinner } from '../../containers/ContainerBits';
import { Notice, Section } from './sections';

const RESTORE_COPY_NAMES = {
  BEFORE_RESTORE: 'Copy from before a restore',
  DURING_RESTORE_CHECK: 'Copy of a restore that was undone',
} as const;

const WARNING = 'rounded-lg border border-amber-500/30 bg-amber-500/10 px-4 py-3 text-sm text-text-primary';

function BackupRow({ backup, onRestore }: { readonly backup: BackupInfo; readonly onRestore: (id: string) => void }) {
  return (
    <tr data-testid={`backup-row-${backup.id}`} className="border-t border-border-primary max-md:flex max-md:flex-wrap max-md:items-center">
      <td className="px-3 py-[9px] max-md:w-full">{formatWhen(backup.timestamp)}<span className="block break-all font-mono text-[11px] text-text-tertiary">{shownBackupId(backup.id)}</span></td>
      <td className="px-3 py-[9px]">{backup.restoreCopy ? RESTORE_COPY_NAMES[backup.restoreCopy] : (backup.type ?? 'MANUAL')}</td>
      <td className="px-3 py-[9px]"><StatusBadge status={backup.status} /></td>
      <td className="px-3 py-[9px] text-text-tertiary">{formatBytes(backup.sizeBytes ?? 0)}</td>
      <td className="px-3 py-[9px] text-right max-md:ml-auto">
        {backup.status === 'COMPLETED' && <button type="button" className="text-purple-400 hover:underline" aria-label={`Restore ${shownBackupId(backup.id) ?? backupName(backup.id, backup.timestamp)}`} onClick={() => onRestore(backup.id)}>Restore</button>}
      </td>
    </tr>
  );
}

function PausedNote({ newest, isPauseBackup }: { readonly newest?: BackupInfo; readonly isPauseBackup: boolean }) {
  const lead = isPauseBackup ? '; the pause took a final backup' : '; the latest completed backup is';
  const detail = newest ? `${lead} ${shownBackupId(newest.id) ?? backupName(newest.id, newest.timestamp)}` : '';
  return <Notice testId="paused-backups">Paused: nightly backups stop while paused{detail}</Notice>;
}

function ScheduleCard({ data }: { readonly data: BackupList | undefined }) {
  const kept = data?.retentionDays == null ? '' : `Backups are kept for ${data.retentionDays} days. `;
  return (
    <Section id="db-backup-schedule" title="Schedule">
      {data && (
        <>
          <p className="text-base text-text-primary">{data.backupEnabled ? describeBackupSchedule(data.schedule) : 'Backups are off'}</p>
          <p className="text-xs text-text-tertiary">{kept}Backups cannot run while the database is paused.</p>
        </>
      )}
    </Section>
  );
}

function BackupHistory({ project, onRestore }: { readonly project: DatabaseInstance; readonly onRestore: (id: string) => void }) {
  const queryClient = useQueryClient();
  const { data, isLoading, isError } = useListBackups(project.projectId);
  const trigger = useTriggerBackup();
  const [started, setStarted] = useState(false);
  const paused = project.status === 'PAUSED';
  const { backups, newestCompleted, isPauseBackup } = backupView(data?.backups, paused, project.pauseBackupId);
  const newestFirst = [...backups].sort((a, b) => b.timestamp.localeCompare(a.timestamp));
  const run = () => {
    setStarted(false);
    trigger.mutate(project.projectId, {
      onSuccess: () => {
        setStarted(true);
        queryClient.invalidateQueries({ queryKey: ['backups', project.projectId] });
      },
    });
  };
  return (
    <>
      {paused && <PausedNote newest={newestCompleted} isPauseBackup={isPauseBackup} />}
      {data?.backupStanding === 'overdue' && <p role="alert" data-testid="backup-overdue" className={WARNING}>No backup has finished for more than a day. Use Back up now. If that one fails too, contact support.</p>}
      {isError && <p role="alert" data-testid="backups-unreadable" className={WARNING}>The backups cannot be read just now. Reload the page; if it keeps failing, contact support.</p>}
      <ScheduleCard data={data} />
      <div className="flex flex-wrap items-center gap-2">
        <button type="button" onClick={run} disabled={trigger.isPending} className="pri">Back up now</button>
        <span className="text-xs text-text-tertiary">Starts a backup now; it appears in the list below.</span>
      </div>
      {started && <output className="block text-xs text-ok-text">Backup started</output>}
      {trigger.isError && <p role="alert" className="break-words text-xs text-bad-text">{serverErrorMessage(trigger.error, 'The backup was not started')}</p>}
      {isLoading && <Spinner />}
      {!isLoading && !isError && newestFirst.length === 0 && <p className="text-sm text-text-secondary">No backups yet. Use Back up now to take the first one.</p>}
      {newestFirst.length > 0 && (
        <div className="overflow-x-auto rounded-[10px] border border-border-primary">
          <table className="w-full min-w-[600px] border-collapse text-[13px] max-md:block max-md:min-w-0">
            <thead className="max-md:hidden"><tr className="bg-surface-card text-left text-text-tertiary">
              <th className="px-3 py-[9px] font-medium">When</th><th className="px-3 py-[9px] font-medium">Type</th><th className="px-3 py-[9px] font-medium">Result</th><th className="px-3 py-[9px] font-medium">Size</th><th className="px-3 py-[9px]" />
            </tr></thead>
            <tbody className="max-md:block">{newestFirst.map((b) => <BackupRow key={b.id} backup={b} onRestore={onRestore} />)}</tbody>
          </table>
        </div>
      )}
    </>
  );
}

function RestoreSections({ project, backupId, onUseLatest }: { readonly project: DatabaseInstance; readonly backupId: string | null; readonly onUseLatest: () => void }) {
  const { data } = useListBackups(project.projectId);
  const mysql = isMySQLProject(project);
  const engine = mysql ? 'mysql' : undefined;
  // The list may be from before a resume, so a Postgres window counts only while the project is paused.
  const restoreWindow = mysql || project.status === 'PAUSED' ? data?.restoreWindow : undefined;
  return (
    <>
      <Section id="db-restore" title="Restore">
        {backupId && (
          <p className="flex flex-wrap items-center gap-2 text-sm text-text-secondary">
            Restoring from {backupName(backupId, data?.backups.find((b) => b.id === backupId)?.timestamp)}.
            <button type="button" className="btn" onClick={onUseLatest}>Use the latest backup instead</button>
          </p>
        )}
        <RestoreForm key={backupId ?? 'latest'} projectId={project.projectId} engine={engine} documentDb={project.documentDb === true} restoreWindow={restoreWindow}
          project={project} latestBackup={data?.latestBackup} interrupted={isRestoreInterrupted(project)} initialMode="in_place" confirmName={project.projectId} backupId={backupId ?? undefined} backupAt={data?.backups.find((b) => b.id === backupId)?.timestamp} />
      </Section>
      <Section id="db-copy" title="Copy into a new project">
        <CopyDatabaseForm projectId={project.projectId} engine={engine} restoreWindow={restoreWindow} latestBackup={data?.latestBackup ?? undefined} />
      </Section>
    </>
  );
}

// Backups, restore and copy. The server asks for an admin on every one of
// these calls, so anyone below that sees the reason and none of the controls.
export function DbBackupsTab({ project }: { readonly project: DatabaseInstance }) {
  const { canAdmin, isLoading } = useProjectRole(project.projectId);
  const [backupId, setBackupId] = useState<string | null>(null);
  if (isLoading) return <Spinner />;
  if (!canAdmin) return <Notice>Only an admin of this organization can back up or restore this database. Ask an admin.</Notice>;
  return (
    <div className="space-y-5" data-testid="db-backups">
      <BackupHistory project={project} onRestore={setBackupId} />
      <RestoreSections project={project} backupId={backupId} onUseLatest={() => setBackupId(null)} />
    </div>
  );
}
