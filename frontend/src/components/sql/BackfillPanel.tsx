import { useEffect, useState } from 'react';
import { useBackfills, useContinueBackfill, useStartBackfill, useStopBackfill } from '../../hooks/useBackfills';
import { serverErrorMessage } from '../../utils/serverError';
import { isActive, type Backfill, type StartBackfill } from '../../types/backfill';
import { countOf } from '../../utils/plural';

interface BackfillPanelProps {
  readonly projectId: string;
  // The statement to run in batches: the selection, or the whole editor.
  readonly getSql: () => string;
  // A statement and settings handed over by the SQL advice (EXC-973). Nothing starts until the user runs it.
  readonly offer?: StartBackfill | null;
}

const FIELD = 'w-28 rounded-lg border border-border-primary bg-surface-secondary px-2 py-1 text-sm text-text-primary';
const BUTTON = 'rounded-lg border border-border-primary px-3 py-1.5 text-xs font-medium text-text-primary hover:bg-surface-hover disabled:opacity-50';
const ALERT = 'mt-2 text-xs text-red-400';
const STATUS: Record<Backfill['status'], string> = {
  running: 'Running',
  waiting_for_lock: 'Waiting for a lock',
  done: 'Done',
  stopped: 'Stopped',
  failed: 'Failed',
};

// BackfillPanel runs an UPDATE over a big table in key-range batches, so no
// batch holds a lock for long, and shows each run's progress.
export function BackfillPanel({ projectId, getSql, offer }: BackfillPanelProps) {
  const [batchSize, setBatchSize] = useState(1000);
  const [pauseMs, setPauseMs] = useState(0);
  const [error, setError] = useState('');
  const [prefilled, setPrefilled] = useState<string | null>(null);
  useEffect(() => {
    if (!offer) return;
    setPrefilled(offer.sql);
    setBatchSize(offer.batchSize);
    setPauseMs(offer.pauseMs);
  }, [offer]);
  const backfills = useBackfills(projectId, true);
  const start = useStartBackfill(projectId);
  const stop = useStopBackfill(projectId);
  const resume = useContinueBackfill(projectId);

  const reportTo = (fallback: string) => ({ onError: (err: unknown) => setError(serverErrorMessage(err, fallback)) });
  const begin = () => {
    setError('');
    start.mutate({ sql: (prefilled ?? getSql()).trim(), batchSize, pauseMs }, {
      ...reportTo('The backfill could not start'),
      onSuccess: () => setPrefilled(null),
    });
  };
  const stopOne = (id: string) => {
    setError('');
    stop.mutate(id, reportTo('The backfill could not stop'));
  };
  const continueOne = (id: string) => {
    setError('');
    resume.mutate(id, reportTo('The backfill could not continue'));
  };

  return (
    <section aria-label="Run in batches" data-testid="backfill-panel" className="rounded-lg border border-border-primary p-4 text-sm">
      <h2 className="font-medium text-text-primary">Run an UPDATE in batches</h2>
      <p className="mt-1 text-xs text-text-secondary">
        Walks the table by primary key, commits each batch on its own and waits out a busy lock. Write the UPDATE so running it twice is harmless, for example SET col = value WHERE col IS NULL.
      </p>
      {prefilled !== null && (
        <div data-testid="backfill-offer" className="mt-3 rounded-lg border border-border-primary p-3">
          <p className="text-xs text-text-secondary">Statement from your SQL, to run in batches once you confirm:</p>
          <pre className="mt-1 whitespace-pre-wrap font-mono text-xs text-text-primary">{prefilled}</pre>
          <button type="button" className={`${BUTTON} mt-2`} onClick={() => setPrefilled(null)}>Use the editor statement instead</button>
        </div>
      )}
      <div className="mt-3 flex flex-wrap items-end gap-3">
        <label className="text-xs text-text-secondary"><span>Rows per batch</span>
          <input type="number" min={1} max={100000} value={batchSize} onChange={(e) => setBatchSize(Number(e.target.value))} className={`${FIELD} mt-1 block`} />
        </label>
        <label className="text-xs text-text-secondary"><span>Pause between batches (ms)</span>
          <input type="number" min={0} max={60000} value={pauseMs} onChange={(e) => setPauseMs(Number(e.target.value))} className={`${FIELD} mt-1 block`} />
        </label>
        <button type="button" className={BUTTON} onClick={begin} disabled={start.isPending} data-testid="start-backfill">Run in batches</button>
      </div>
      {error && <p role="alert" className={ALERT}>{error}</p>}
      {backfills.isError && <p role="alert" className={ALERT}>{serverErrorMessage(backfills.error, 'The backfills could not be loaded')}</p>}
      <ul className="mt-3 space-y-2">
        {(backfills.data ?? []).map((backfill) => (
          <BackfillRow
            key={backfill.id}
            backfill={backfill}
            stopping={stop.isPending && stop.variables === backfill.id}
            continuing={resume.isPending && resume.variables === backfill.id}
            onStop={() => stopOne(backfill.id)}
            onContinue={() => continueOne(backfill.id)}
          />
        ))}
      </ul>
    </section>
  );
}

interface BackfillRowProps {
  readonly backfill: Backfill;
  readonly stopping: boolean;
  readonly continuing: boolean;
  readonly onStop: () => void;
  readonly onContinue: () => void;
}

const canContinue = (backfill: Backfill) => backfill.status === 'stopped' || backfill.status === 'failed';

function BackfillRow({ backfill, stopping, continuing, onStop, onContinue }: BackfillRowProps) {
  const percent = backfill.progress === null ? null : Math.round(backfill.progress * 100);
  const progressNote = percent === null ? '' : `, ${percent}%`;
  const stoppingNote = backfill.stopRequested && isActive(backfill) ? ' (stopping)' : '';
  return (
    <li className="rounded-lg bg-surface-secondary p-3" data-testid="backfill-row">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="font-mono text-xs text-text-primary">{backfill.table}</span>
        <span className="text-xs text-text-secondary">{STATUS[backfill.status]}{stoppingNote}</span>
      </div>
      {percent !== null && (
        <progress aria-label={`Progress of ${backfill.table}`} value={percent} max={100} className="mt-2 block h-2 w-full overflow-hidden rounded accent-purple-500" />
      )}
      <p className="mt-1 text-xs text-text-tertiary">{backfill.rowsDone.toLocaleString()} rows changed in {countOf(backfill.batches, 'batch', 'batches')}{progressNote}</p>
      {backfill.message && <p className="mt-1 text-xs text-text-secondary">{backfill.message}</p>}
      <div className="mt-2 flex gap-2">
        {isActive(backfill) && (
          <button type="button" className={BUTTON} onClick={onStop} disabled={backfill.stopRequested || stopping} aria-label={`Stop backfill of ${backfill.table}`}>Stop</button>
        )}
        {canContinue(backfill) && (
          <button type="button" className={BUTTON} onClick={onContinue} disabled={continuing} aria-label={`Continue backfill of ${backfill.table}`}>Continue</button>
        )}
      </div>
    </li>
  );
}
