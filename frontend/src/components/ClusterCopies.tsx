import { useState } from 'react';
import { ConfirmModal } from './ui/ConfirmModal';
import { refusalMessage, useSetCopies, type ClusterSettings } from '../api/clusterSettings';
import { COMPACT_INPUT_CLASS } from './ui/inputStyles';

const buttonClass =
  'px-3 py-1.5 bg-accent-primary hover:opacity-90 text-white text-xs font-medium rounded-lg transition-colors disabled:opacity-50 disabled:cursor-not-allowed';

const MEANING: Record<number, string> = {
  1: 'one copy: no standby, so a machine failure means downtime until restore',
  2: 'one standby: automatic failover, a write may be lost if the standby is down at the time',
  3: 'two standbys: automatic failover, and once all three copies are ready no acknowledged write is lost',
};

// Measured on a three-node cluster (EXC-1025): adding or removing copies does not
// restart the primary, and writes pause for under two seconds. The exception is a
// database made before the one-per-machine rule was set at its first copy: its first
// growth adds the rule, so its primary restarts once and writes fail for 10 to 15 seconds.
function writeNote(from: number, to: number, growRestartsPrimary: boolean): string {
  if (to < from) {
    return 'The extra copies and their disks are removed. The primary keeps running; writes may pause for a moment.';
  }
  if (growRestartsPrimary) {
    return 'New copies take time to catch up. This database was created before copies could be added without a restart, so adding its first copy restarts its primary once: writes fail for about 10 to 15 seconds. Changing the copies afterwards does not restart it.';
  }
  return 'New copies take time to catch up. The primary keeps running; writes may pause for a moment.';
}

const copiesWord = (count: number) => (count === 1 ? 'copy' : 'copies');

interface ClusterCopiesProps {
  readonly projectId: string;
  readonly settings: ClusterSettings;
  readonly busy: boolean;
}

// ClusterCopies is how many copies of the database run, one per node, up to
// the plan's maximum (EXC-952). It renders nothing while choosing is off.
export function ClusterCopies({ projectId, settings, busy }: ClusterCopiesProps) {
  const change = useSetCopies(projectId);
  const [wanted, setWanted] = useState(settings.instances);
  const [confirming, setConfirming] = useState(false);
  if (settings.maxCopies < 1) return null;

  const options = Array.from({ length: settings.maxCopies }, (_, index) => index + 1);
  return (
    <div data-testid="copies-card">
      <p data-testid="copies-readout">
        <span className="text-text-primary font-medium">
          {settings.instances} {copiesWord(settings.instances)}
        </span>
        : {MEANING[settings.instances] ?? ''}. The plan allows up to {settings.maxCopies}; each copy
        needs a machine of its own and counts against the plan.
      </p>
      {settings.canChange && (
        <div className="flex items-center gap-2 mt-2">
          <select
            value={wanted}
            onChange={(event) => setWanted(Number(event.target.value))}
            aria-label="Number of copies"
            data-testid="copies-select"
            className={COMPACT_INPUT_CLASS}
          >
            {options.map((count) => (
              <option key={count} value={count}>
                {count}
              </option>
            ))}
          </select>
          <button
            type="button"
            className={buttonClass}
            disabled={(wanted === settings.instances && !change.isError) || busy || change.isPending}
            onClick={() => setConfirming(true)}
            data-testid="copies-apply-btn"
          >
            Change copies
          </button>
        </div>
      )}
      {change.isError && (
        <p className="text-color-error mt-1" data-testid="cluster-settings-error">
          {refusalMessage(change.error)}
        </p>
      )}
      <ConfirmModal
        open={confirming}
        onClose={() => setConfirming(false)}
        onConfirm={() => {
          setConfirming(false);
          change.mutate(wanted);
        }}
        title={`Run ${wanted} ${copiesWord(wanted)}`}
        message={`The database goes from ${settings.instances} to ${wanted} ${copiesWord(wanted)} of ${settings.cpu} CPU and ${settings.memory} memory each, one per machine, while it keeps running. ${writeNote(settings.instances, wanted, settings.growRestartsPrimary)}`}
        confirmLabel="Change"
        loading={change.isPending}
      />
    </div>
  );
}
