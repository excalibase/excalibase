import { useState } from 'react';
import { heldBackupErrorText, useHeldBackupDownload, useHeldBackups, useRestoreHeldBackup, type HeldBackup } from '../api/heldBackups';

const KB = 1024;
const SIZE_UNITS = ['B', 'KiB', 'MiB', 'GiB', 'TiB'];

function sizeText(bytes: number): string {
  let value = bytes;
  let unit = 0;
  while (value >= KB && unit < SIZE_UNITS.length - 1) {
    value /= KB;
    unit += 1;
  }
  return `${Number.isInteger(value) ? value : value.toFixed(1)} ${SIZE_UNITS[unit]}`;
}

function dayText(iso: string): string {
  return new Date(iso).toLocaleDateString();
}

// The kinds, types and states of a held backup are the server's codes; a member reads these words for them.
const WORDS: Record<string, string> = {
  app_disk: 'app disk', app_disk_tar: 'disk archive', app_no_disk: 'no disk', storage: 'files', bucket_files: 'stored files',
  pg_dump: 'database dump', mysqldump: 'database dump', pg_basebackup: 'full copy', full: 'full copy',
  COMPLETED: 'Complete', FAILED: 'Failed', RUNNING: 'In progress',
};
const wordsFor = (code: string): string => WORDS[code] ?? code;

const ACTION_CLASS = 'px-2 py-1 rounded border border-border-primary text-text-primary disabled:opacity-50 disabled:cursor-not-allowed';

const UNSAFE_LINK_TEXT = 'The download link was not a secure link, so it was not opened.';

// A restore never brings back the app's users (heldPlatformSchemas). Whether the file holds them depends on the dump:
// pg_dump takes the whole database, and MySQL keeps the users in a database of their own that mysqldump does not read.
const USERS_LEFT_OUT = "Your app's users and sign-in data are not brought back.";
const USERS_IN_FILE: Record<string, string> = {
  pg_dump: ' The downloaded file still holds them.',
  mysqldump: ' The downloaded file does not hold them either.',
};

// The record of a kept backup holds neither the copies nor the disk of the old database, so a restore takes the plan's
// start for both. Copies cannot be added in Studio for MySQL.
const COMES_BACK = 'It comes back with one copy and the disk your plan starts with, even if the old one had more.';
// The way on when the plan's disk is too small: a restore always starts with that disk.
const DOWNLOAD_INSTEAD = ' You can then download it and load it yourself into a database with a larger disk.';
const LARGER_LATER: Record<string, string> = {
  pg_dump: ' Where your plan allows it, you can make the disk larger and add copies afterwards.',
  mysqldump: ' Where your plan allows it, you can make the disk larger afterwards.',
};

// What a downloaded file holds, said beside Download where a customer could take it wrong. A DocumentDB backup is a
// physical copy of the whole server.
const FILE_HOLDS: Record<string, string> = {
  mysqldump: "This file does not hold your app's users and sign-in data.",
  pg_basebackup: "This file is a copy of the whole database server, so your app's users and sign-in data are in it.",
};

// Only a secure link is followed: the link comes from the server, but a javascript: or data: URL would run in this page.
function isSecureLink(url: string): boolean {
  try {
    return new URL(url).protocol === 'https:';
  } catch {
    return false;
  }
}

// Restore loads the backup into a new database of its project and never changes what exists; download hands over its file.
function Row({ backup, orgId }: Readonly<{ backup: HeldBackup; orgId: string }>) {
  const [confirming, setConfirming] = useState(false);
  const [name, setName] = useState('');
  const restore = useRestoreHeldBackup(orgId);
  const usersNote = `${USERS_LEFT_OUT}${USERS_IN_FILE[backup.type] ?? ''}`;
  const download = useHeldBackupDownload(orgId);
  const [unsafeLink, setUnsafeLink] = useState(false);
  const startRestore = () => {
    download.reset();
    setUnsafeLink(false);
    restore.mutate({ backupId: backup.id, databaseName: name.trim() }, { onSuccess: () => setConfirming(false) });
  };
  const startDownload = () => {
    restore.reset();
    setUnsafeLink(false);
    download.mutate(backup.id, {
      onSuccess: (link) => {
        if (isSecureLink(link.url)) window.location.assign(link.url);
        else setUnsafeLink(true);
      },
    });
  };
  return (
    <>
      <tr data-testid="held-backup" className="border-t border-border-primary">
        <td className="py-2 pr-4 text-text-primary">{backup.projectName || backup.projectId}</td>
        <td className="py-2 pr-4">{wordsFor(backup.kind)} {backup.serviceId}</td>
        <td className="py-2 pr-4">{wordsFor(backup.type)}</td>
        <td className="py-2 pr-4">{wordsFor(backup.status)}</td>
        <td className="py-2 pr-4">{sizeText(backup.sizeBytes)}</td>
        <td className="py-2 pr-4">{dayText(backup.takenAt)}</td>
        <td className="py-2 pr-4">{dayText(backup.retainedUntil)}</td>
        <td className="py-2 space-x-2 whitespace-nowrap">
          <button type="button" className={ACTION_CLASS} disabled={!backup.restorable || restore.isPending}
            title={backup.restorable ? undefined : 'Cannot be restored; download it instead'} onClick={() => { download.reset(); setConfirming(true); }}>Restore</button>
          <button type="button" className={ACTION_CLASS} disabled={!backup.downloadable || download.isPending}
            title={backup.downloadable ? undefined : 'Nothing to download'} onClick={startDownload}>Download</button>
          {backup.downloadable && FILE_HOLDS[backup.type] && (
            <p className="mt-1 max-w-[18rem] whitespace-normal text-xs text-text-secondary">{FILE_HOLDS[backup.type]}</p>
          )}
        </td>
      </tr>
      {confirming && (
        <tr data-testid="held-restore-confirm">
          <td colSpan={8} className="pb-3">
            <div className="p-3 rounded border border-border-primary space-y-2">
              <p className="text-text-primary">Restore into a new database of {backup.projectName || backup.projectId}?</p>
              <p>Nothing that exists is changed: the data is loaded into a new database, which counts against your plan and credit like any new database.</p>
              <p className="text-text-primary">{COMES_BACK}{LARGER_LATER[backup.type] ?? ''} If the data does not fit that disk, the restore does not finish and the new database is removed. This backup stays until {dayText(backup.retainedUntil)}.{backup.downloadable ? DOWNLOAD_INSTEAD : ''}</p>
              <p className="text-text-primary">{usersNote}</p>
              <label className="block">Name for the new database (needed if the project already has one)
                <input className="ml-2 px-2 py-1 rounded border border-border-primary bg-transparent" value={name} maxLength={63}
                  onChange={(event) => setName(event.target.value)} />
              </label>
              <div className="space-x-2">
                <button type="button" className={ACTION_CLASS} disabled={restore.isPending} onClick={startRestore}>Restore into a new database</button>
                <button type="button" className={ACTION_CLASS} onClick={() => setConfirming(false)}>Cancel</button>
              </div>
            </div>
          </td>
        </tr>
      )}
      {restore.data && (
        <tr><td colSpan={8} role="status" className="pb-2 text-text-primary">
          Restoring into a new database ({restore.data.databaseId}). It shows as restoring in the project and becomes active when its data is in. {usersNote}
        </td></tr>
      )}
      {restore.error && (
        <tr><td colSpan={8} role="alert" className="pb-2 text-bad-text">{heldBackupErrorText(restore.error, 'The restore did not start. Try again.')}</td></tr>
      )}
      {download.error && (
        <tr><td colSpan={8} role="alert" className="pb-2 text-bad-text">{heldBackupErrorText(download.error, 'The download did not start. Try again.')}</td></tr>
      )}
      {unsafeLink && (
        <tr><td colSpan={8} role="alert" className="pb-2 text-bad-text">{UNSAFE_LINK_TEXT}</td></tr>
      )}
    </>
  );
}

// Backups kept after a database was removed, until the day shown. An admin restores one into a new database or downloads its file.
export function HeldBackupsSection({ orgId }: Readonly<{ orgId: string }>) {
  const { data, isError, isLoading } = useHeldBackups(orgId);
  const backups = data?.backups;
  return (
    <div className="p-4 bg-surface-card border border-border-primary rounded-[10px] space-y-3 text-[13px]" data-testid="held-backups">
      <h3 className="font-semibold text-text-primary">Backups kept from deleted projects</h3>
      <p className="text-sm text-text-secondary">{data ? `Held for ${data.retentionDays} days after a project is deleted, then removed. ` : ''}A backup that cannot be restored can still be downloaded.</p>
      {isLoading && <p className="text-sm text-text-secondary">Loading…</p>}
      {isError && <p role="alert" className="text-sm text-bad-text">The held backups could not be loaded.</p>}
      {backups?.length === 0 && <p className="text-sm text-text-secondary">No backups are being kept.</p>}
      {backups && backups.length > 0 && (
        <table className="w-full text-sm text-text-secondary text-left">
          <thead>
            <tr>
              <th className="pb-1 pr-4 font-medium">Project</th>
              <th className="pb-1 pr-4 font-medium">Service</th>
              <th className="pb-1 pr-4 font-medium">Type</th>
              <th className="pb-1 pr-4 font-medium">Status</th>
              <th className="pb-1 pr-4 font-medium">Size</th>
              <th className="pb-1 pr-4 font-medium">Taken</th>
              <th className="pb-1 pr-4 font-medium">Kept until</th>
              <th className="pb-1 font-medium">Actions</th>
            </tr>
          </thead>
          <tbody>{backups.map((backup) => <Row key={backup.id} backup={backup} orgId={orgId} />)}</tbody>
        </table>
      )}
    </div>
  );
}
