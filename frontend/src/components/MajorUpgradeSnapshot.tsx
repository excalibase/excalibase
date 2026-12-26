import { Download } from 'lucide-react';
import { snapshotExportAction, snapshotExportFields } from '../hooks/useSnapshots';

interface MajorUpgradeSnapshotProps {
  readonly projectId: string;
  readonly currentName: string;
  readonly disabled: boolean;
  readonly acknowledged: boolean;
  readonly onAcknowledge: (acknowledged: boolean) => void;
}

// The snapshot a customer keeps before an upgrade (EXC-1321): the same export
// as the Snapshots page, complete, in the format pg_restore loads.
export function MajorUpgradeSnapshot({ projectId, currentName, disabled, acknowledged, onAcknowledge }: MajorUpgradeSnapshotProps) {
  return (
    <div className="rounded-md border border-border-primary p-3 mb-3" data-testid="major-upgrade-snapshot">
      <p className="text-xs text-text-secondary mb-2">
        The snapshot is a file of this project&apos;s database that you keep, and load with <code className="font-mono">pg_restore</code>{' '}
        into a {currentName} database. It leaves out your app&apos;s users and sign-in data (the auth schema), database
        logins and any other database. Changes made after the download are not in it. Let the download finish before you
        upgrade.
      </p>
      <form method="post" action={snapshotExportAction(projectId)}>
        {snapshotExportFields({ format: 'custom' }).map(([name, value]) => (
          <input key={name} type="hidden" name={name} value={value} />
        ))}
        <button
          type="submit"
          disabled={disabled}
          className="flex items-center gap-2 px-3 py-1.5 rounded-lg border border-border-primary text-text-primary text-sm font-medium hover:bg-surface-hover disabled:opacity-50 disabled:cursor-not-allowed"
        >
          <Download className="w-4 h-4" />
          Download snapshot
        </button>
      </form>
      <label className="flex items-start gap-2 mt-3 text-sm text-text-primary">
        <input
          type="checkbox"
          className="mt-1"
          checked={acknowledged}
          onChange={(event) => onAcknowledge(event.target.checked)}
          data-testid="major-upgrade-way-back-ack"
        />
        <span>I have downloaded a snapshot, or I do not need a way back</span>
      </label>
    </div>
  );
}
