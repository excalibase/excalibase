import { formatWhen } from '../components/containers/appCopy';

// A MySQL run is filed under a name the platform made: it is named by its date and time.
const PLATFORM_NAMED = /^(moco-backup-|manual-\d{8}-\d{6}$|scheduled-\d+$)/;

// The id a customer may read under a backup, or nothing for a name of the platform's own.
export const shownBackupId = (id: string): string | undefined => (PLATFORM_NAMED.test(id) ? undefined : id);

// How a sentence names a backup: by its id, or by when it was taken.
export function backupName(id: string, takenAt?: string): string {
  const shown = shownBackupId(id);
  if (shown) return `backup ${shown}`;
  return takenAt ? `the backup of ${formatWhen(takenAt)}` : 'the chosen backup';
}
