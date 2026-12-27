import { useId, useRef, useState } from 'react';
import { Download } from 'lucide-react';
import { SnapshotLoadHelp } from './SnapshotLoadHelp';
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
  // The form answers into a hidden frame, so an error cannot replace Studio and
  // a large file still streams to disk. A download never loads the frame; any
  // other answer does, and the server does not let a frame read it.
  const frame = `snapshot-download-${useId()}`;
  const sent = useRef(false);
  const [failed, setFailed] = useState(false);
  return (
    <div className="rounded-md border border-border-primary p-3 mb-3" data-testid="major-upgrade-snapshot">
      <p className="text-xs text-text-secondary mb-2">
        The snapshot is a file of this project&apos;s database that you keep, and load with <code className="font-mono">pg_restore</code>{' '}
        into a {currentName} database. It leaves out your app&apos;s users and sign-in data (the auth schema), database
        logins and any other database. Changes made after the download are not in it. Let the download finish before you
        upgrade.
      </p>
      <div className="mb-3"><SnapshotLoadHelp /></div>
      <form
        method="post"
        action={snapshotExportAction(projectId)}
        target={frame}
        onSubmit={() => {
          sent.current = true;
          setFailed(false);
        }}
      >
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
      <iframe name={frame} title="Snapshot download" className="hidden" onLoad={() => setFailed(sent.current)} />
      {failed && (
        <p role="alert" className="text-xs text-color-error mt-2" data-testid="major-upgrade-snapshot-failed">
          The snapshot download did not start. Another snapshot of this project may still be downloading: wait for it
          to finish and try again. If it keeps failing, contact support.
        </p>
      )}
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
