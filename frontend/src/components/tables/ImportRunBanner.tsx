import { useEffect, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { checkingSentence, IMPORT_POLL_MS, listImportRuns, type ImportRun } from '../../api/tableImport';
import { useProjectRead } from '../../hooks/useProjectGate';

// A result older than this is no longer news.
const NEWS_MS = 24 * 60 * 60 * 1000;

const dismissedKey = (projectId: string) => `import-run-dismissed:${projectId}`;
// The dismissed ids, newest first; no more are kept than the list answers.
const KEPT_DISMISSALS = 10;
const readDismissed = (projectId: string) => (localStorage.getItem(dismissedKey(projectId)) ?? '').split(',');

const isNews = (run: ImportRun) =>
  run.status === 'RUNNING' || Date.now() - Date.parse(run.finishedAt ?? '') < NEWS_MS;

function sentence(run: ImportRun): string {
  const table = `${run.schema}.${run.table}`;
  if (run.status === 'RUNNING') {
    return run.checking
      ? checkingSentence(run)
      : `Importing into ${table}. It carries on if you leave this page.`;
  }
  if (run.status === 'COMPLETED') {
    return run.rows ? `Imported ${run.rows} rows into ${table}.` : `The import into ${table} finished. Check the table for the row count.`;
  }
  const rows = (run.rowErrors ?? []).slice(0, 3).map((e) => `line ${e.line}: ${e.message}`);
  return [`Import into ${table}:`, run.error, ...rows].join(' ');
}

// The run to speak of: one still being checked first, then a checked one's result, else the newest.
function runToShow(runs: ImportRun[], dismissed: readonly string[]): ImportRun | undefined {
  return (
    runs.find((run) => run.checking && run.status === 'RUNNING') ??
    runs.find((run) => run.checking && !dismissed.includes(run.id) && isNews(run)) ??
    runs[0]
  );
}

// ImportRunBanner says how the project's latest import that answered 202 stands, also after a reload (EXC-1179).
export function ImportRunBanner({ projectId, pollMs = IMPORT_POLL_MS }: { readonly projectId: string; readonly pollMs?: number }) {
  const queryClient = useQueryClient();
  const { ask } = useProjectRead(projectId, 'developer');
  const [dismissed, setDismissed] = useState(() => readDismissed(projectId));
  const { data } = useQuery({
    queryKey: ['import-runs', projectId],
    queryFn: () => listImportRuns(projectId),
    enabled: !!projectId && ask,
    refetchInterval: (query) => (query.state.data?.some?.((run) => run.status === 'RUNNING') ? pollMs : false),
  });
  const runs = Array.isArray(data) ? data : [];
  const latest = runToShow(runs, dismissed);
  const completed = runs.filter((run) => run.status === 'COMPLETED').map((run) => run.id).join();

  useEffect(() => {
    if (completed) queryClient.invalidateQueries({ queryKey: ['schema-tables', projectId] });
  }, [completed, projectId, queryClient]);

  // An import answered on the spot has already told its caller how it ended.
  if (!latest?.accepted || dismissed.includes(latest.id) || !isNews(latest)) return null;

  const dismiss = () => {
    const kept = [latest.id, ...dismissed].filter(Boolean).slice(0, KEPT_DISMISSALS);
    localStorage.setItem(dismissedKey(projectId), kept.join(','));
    setDismissed(kept);
  };
  const failed = latest.status === 'FAILED' || latest.status === 'UNKNOWN';
  return (
    <div
      className={`flex items-start justify-between gap-3 border-b border-border-primary px-4 py-2 text-xs ${failed ? 'text-red-400' : 'text-text-secondary'}`}
      role="status"
      data-testid="import-run-banner"
    >
      <span>{sentence(latest)}</span>
      {latest.status !== 'RUNNING' && (
        <button type="button" onClick={dismiss} className="shrink-0 text-text-tertiary hover:text-text-primary">
          Dismiss
        </button>
      )}
    </div>
  );
}
