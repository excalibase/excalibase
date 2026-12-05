import { useHeldBackups, type HeldBackup } from '../api/heldBackups';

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

function Row({ backup }: Readonly<{ backup: HeldBackup }>) {
  return (
    <tr data-testid="held-backup" className="border-t border-border-primary">
      <td className="py-2 pr-4 text-text-primary">{backup.projectName || backup.projectId}</td>
      <td className="py-2 pr-4">{backup.kind} {backup.serviceId}</td>
      <td className="py-2 pr-4">{backup.type}</td>
      <td className="py-2 pr-4">{backup.status}</td>
      <td className="py-2 pr-4">{sizeText(backup.sizeBytes)}</td>
      <td className="py-2 pr-4">{dayText(backup.takenAt)}</td>
      <td className="py-2">{dayText(backup.retainedUntil)}</td>
    </tr>
  );
}

// Backups kept after a project was deleted, until the day shown. Read-only: nothing restores them yet.
export function HeldBackupsSection({ orgId }: Readonly<{ orgId: string }>) {
  const { data, isError, isLoading, featureOn } = useHeldBackups(orgId);
  const backups = data?.backups;
  if (!featureOn) return null;
  return (
    <div className="p-4 bg-surface-card border border-border-primary rounded-lg space-y-3" data-testid="held-backups">
      <h3 className="font-semibold text-text-primary">Backups kept from deleted projects</h3>
      <p className="text-sm text-text-secondary">{data ? `Held for ${data.retentionDays} days after a project is deleted, then removed. ` : ''}Restoring one is not available yet.</p>
      {isLoading && <p className="text-sm text-text-secondary">Loading…</p>}
      {isError && <p role="alert" className="text-sm text-red-400">The held backups could not be loaded.</p>}
      {backups && backups.length === 0 && <p className="text-sm text-text-secondary">No backups are being kept.</p>}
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
              <th className="pb-1 font-medium">Kept until</th>
            </tr>
          </thead>
          <tbody>{backups.map((backup) => <Row key={backup.id} backup={backup} />)}</tbody>
        </table>
      )}
    </div>
  );
}
