import { useState } from 'react';
import { ConfirmModal } from './ui/ConfirmModal';
import { refusalMessage, useSetCopies, type ClusterSettings } from '../api/clusterSettings';

const buttonClass =
  'px-3 py-1.5 bg-accent-primary hover:opacity-90 text-white text-xs font-medium rounded-lg transition-colors disabled:opacity-50 disabled:cursor-not-allowed';
const inputClass =
  'px-2 py-1 text-xs rounded border border-border-primary bg-surface-primary text-text-primary';

const MEANING: Record<number, string> = {
  1: 'one copy: no standby, so a machine failure means downtime until restore',
  2: 'one standby: automatic failover, a write may be lost if the standby is down at the time',
  3: 'two standbys: automatic failover, and once all three copies are ready no acknowledged write is lost',
};

// Measured on a three-node cluster: dropping to one copy restarts the primary,
// and three copies restart it once more when all are ready.
function writeNote(from: number, to: number): string {
  if (to < from) {
    return 'The extra copies and their disks are removed. Writes fail for about 20 seconds while the primary restarts.';
  }
  return to === 3
    ? 'New copies take time to catch up. Once all three are ready the database restarts its primary once, which fails writes for about 10 seconds.'
    : 'New copies take time to catch up.';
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
            className={inputClass}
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
        message={`The database goes from ${settings.instances} to ${wanted} ${copiesWord(wanted)} of ${settings.cpu} CPU and ${settings.memory} memory each, one per machine, while it keeps running. ${writeNote(settings.instances, wanted)}`}
        confirmLabel="Change"
        loading={change.isPending}
      />
    </div>
  );
}
