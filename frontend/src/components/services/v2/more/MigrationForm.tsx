import { INPUT_CLASS } from '../../../ui/inputStyles';
import { SqlAdvicePanel } from '../../../sql/SqlAdvicePanel';
import type { HeldQuery } from '../../../../hooks/useSchemaQuery';
import type { MigrationRequest } from '../../../../hooks/useMigrations';
import { Field, formCard } from './MoreParts';

interface Props {
  readonly form: MigrationRequest;
  readonly held: HeldQuery | null;
  readonly refusal: string | null;
  readonly busy: boolean;
  readonly onChange: (changes: Partial<MigrationRequest>) => void;
  readonly onSubmit: () => void;
  readonly onCancel: () => void;
  readonly onRunAnyway: () => void;
  readonly onDismissAdvice: () => void;
}

// The migration to apply: version, name, description and the SQL. Risky SQL is held with its advice before anything runs.
export function MigrationForm({ form, held, refusal, busy, onChange, onSubmit, onCancel, onRunAnyway, onDismissAdvice }: Props) {
  const ready = form.version.trim() !== '' && form.name.trim() !== '' && form.sql.trim() !== '';
  return (
    <form className={`${formCard} mb-3`} aria-label="New migration" onSubmit={(event) => { event.preventDefault(); if (ready && !busy) onSubmit(); }}>
      <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
        <Field id="migration-version" label="Version"><input id="migration-version" className={INPUT_CLASS} value={form.version} placeholder="V3" onChange={(e) => onChange({ version: e.target.value })} /></Field>
        <Field id="migration-name" label="Name"><input id="migration-name" className={INPUT_CLASS} value={form.name} placeholder="add_orders_table" onChange={(e) => onChange({ name: e.target.value })} /></Field>
      </div>
      <Field id="migration-desc" label="Description"><input id="migration-desc" className={INPUT_CLASS} value={form.description ?? ''} placeholder="Optional description" onChange={(e) => onChange({ description: e.target.value })} /></Field>
      <Field id="migration-sql" label="SQL"><textarea id="migration-sql" rows={10} className={`${INPUT_CLASS} font-mono`} value={form.sql} placeholder="ALTER TABLE orders ADD COLUMN shipped_at timestamptz;" onChange={(e) => onChange({ sql: e.target.value })} /></Field>
      {refusal && <p role="alert" className="text-sm text-bad-text">{refusal}</p>}
      {held && <SqlAdvicePanel held={held} onUseSafe={(safe) => onChange({ sql: safe })} onRunAnyway={onRunAnyway} onDismiss={onDismissAdvice} />}
      <div className="flex gap-2">
        <button type="submit" className="pri" disabled={!ready || busy}>{busy ? 'Working…' : 'Review and apply'}</button>
        <button type="button" className="btn" onClick={onCancel}>Cancel</button>
      </div>
    </form>
  );
}
