import type { HeldQuery } from '../../hooks/useSchemaQuery';
import type { StartBackfill } from '../../types/backfill';

interface SqlAdvicePanelProps {
  readonly held: HeldQuery;
  readonly onUseSafe: (safeQuery: string) => void;
  readonly onRunAnyway: () => void;
  readonly onDismiss: () => void;
  // Hands a bulk UPDATE to the batched backfill, prefilled. Left out, the offer is not shown.
  readonly onRunAsBackfill?: (offer: StartBackfill) => void;
}

const BUTTON = 'rounded-lg border border-border-primary px-3 py-1.5 text-xs font-medium text-text-primary hover:bg-surface-hover';

// SqlAdvicePanel says what a statement would lock or break and offers the
// safer version. The statement has not run; it can still run as written.
export function SqlAdvicePanel({ held, onUseSafe, onRunAnyway, onDismiss, onRunAsBackfill }: SqlAdvicePanelProps) {
  return (
    <section aria-label="Before this runs" data-testid="sql-advice" className="rounded-lg border border-amber-500/40 bg-amber-500/10 p-4 text-sm">
      <h2 className="font-medium text-amber-400">Before this runs</h2>
      <ul className="mt-2 space-y-2 text-text-secondary">
        {held.advice.map((finding) => (
          <li key={`${finding.statement}-${finding.code}-${finding.message}`}>
            <span className="text-text-primary">Statement {finding.statement}: </span>
            {finding.message}
            {finding.runOutsideTransaction && finding.safeSql && (
              <span data-testid="sql-advice-own-run" className="mt-1 block font-mono text-xs text-text-tertiary">
                Run on its own, outside a transaction: {finding.safeSql}
              </span>
            )}
            <ApiNames label="GraphQL" names={finding.graphql} />
            <ApiNames label="REST" names={finding.rest} />
            {finding.followUp && (
              <span className="mt-1 block font-mono text-xs text-text-tertiary">Then run: {finding.followUp}</span>
            )}
            {finding.backfill && onRunAsBackfill && (
              <button type="button" className={`${BUTTON} mt-2 block`} onClick={() => onRunAsBackfill(finding.backfill as StartBackfill)}>
                Run as batched backfill
              </button>
            )}
          </li>
        ))}
      </ul>
      <div className="mt-3 flex flex-wrap gap-2">
        {held.safeQuery && (
          <button type="button" className={BUTTON} onClick={() => onUseSafe(held.safeQuery ?? '')}>
            Use the safe version
          </button>
        )}
        <button type="button" className={BUTTON} onClick={onRunAnyway}>Run anyway</button>
        <button type="button" className={BUTTON} onClick={onDismiss}>Cancel</button>
      </div>
    </section>
  );
}

function ApiNames({ label, names }: { readonly label: string; readonly names?: string[] }) {
  if (!names?.length) return null;
  return (
    <span className="mt-1 block text-xs text-text-tertiary">
      {label}:
      <ul className="ml-4 list-disc font-mono">
        {names.map((name) => <li key={name}>{name}</li>)}
      </ul>
    </span>
  );
}
