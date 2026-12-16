import { failureHeadline } from '../../../../utils/stageLabels';
import { ProvisionFailure } from '../../../shared/ProvisionFailure';
import type { DatabaseInstance } from '../../../../types';

interface RollbackResult { readonly name: string; readonly ok: boolean; readonly error?: string }

// A malformed or absent rollback log renders no rollback section rather than throwing.
function parseRollbackLog(log?: string): RollbackResult[] {
  if (!log) return [];
  try {
    return JSON.parse(log) as RollbackResult[];
  } catch {
    return [];
  }
}

export function FailedBanner({ project }: { readonly project: DatabaseInstance }) {
  const results = parseRollbackLog(project.rollbackLog);
  return (
    <div role="alert" data-testid="settings-failed" className="rounded-lg border border-bad-border bg-bad-surface p-4 text-[13px]">
      <p className="mb-1 font-semibold text-bad-text">{failureHeadline(project.failureStage ?? project.currentStage)}</p>
      <ProvisionFailure reason={project.failureReason} kind={project.failureKind} message={project.failureMessage}
        detail={results.length > 0 ? <RollbackLog results={results} /> : undefined} />
    </div>
  );
}

function RollbackLog({ results }: { readonly results: RollbackResult[] }) {
  return (
    <div className="mt-2">
      <p className="text-xs text-text-tertiary">Rollback log ({results.length} action{results.length === 1 ? '' : 's'})</p>
      <ul className="mt-2 space-y-1 font-mono text-xs">
        {results.map((r, i) => (
          <li key={`${r.name}-${i}`} className={r.ok ? 'text-ok-text' : 'text-bad-text'}>
            {r.ok ? 'Done' : 'Failed'}: {r.name}{r.error ? `: ${r.error}` : ''}
          </li>
        ))}
      </ul>
    </div>
  );
}
