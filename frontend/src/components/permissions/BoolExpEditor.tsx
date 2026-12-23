import { useCallback, useState } from 'react';
import { matchesEveryRowText, ownerOnlyExpression, requireSecondStep } from '../../utils/permissionRules';
import { VisualJsonEditor } from '../policyEditor/VisualJsonEditor';
import { BoolExpVisual } from './BoolExpVisual';
import { formatTree, parseTree } from './boolExpTree';

interface BoolExpEditorProps {
  readonly id: 'filter' | 'check';
  readonly label: string;
  readonly help: string;
  readonly value: string;
  readonly error?: string;
  readonly columns: string[];
  /** The project may ask end users for a second sign-in step (flag authmfa): offer to require it. */
  readonly onChange: (text: string) => void;
  // Told while a typed value is not in the expression yet, so Save can be held.
  readonly onPendingChange?: (pending: boolean) => void;
}

const chipClass =
  'px-2 py-1 text-xs rounded-md border border-border-primary text-text-secondary hover:text-text-primary hover:bg-surface-hover disabled:opacity-50';

/** A Hasura boolean expression, on a Visual tab or as JSON, with the two presets most tables need. */
export function BoolExpEditor({ id, label, help, value, error, columns, onChange, onPendingChange }: BoolExpEditorProps) {
  const [ownerColumn, setOwnerColumn] = useState('');
  const inputId = `perm-${id}`;
  const [pending, setPending] = useState(false);
  const reportPending = useCallback((next: boolean) => {
    setPending(next);
    onPendingChange?.(next);
  }, [onPendingChange]);

  return (
    <div className="space-y-2">
      <p className="text-sm font-medium text-text-secondary">{label}</p>
      <p className="text-xs text-text-tertiary">{help}</p>
      <div className="flex flex-wrap items-center gap-2">
        <button type="button" className={chipClass} onClick={() => onChange('{}')}>
          Without any checks
        </button>
        <select
          aria-label={`Owner column for ${label}`}
          value={ownerColumn}
          onChange={(e) => setOwnerColumn(e.target.value)}
          className="px-2 py-1 text-xs rounded-md border border-border-primary bg-bg-primary text-text-primary"
        >
          <option value="">owner column…</option>
          {columns.map((column) => (
            <option key={column} value={column}>
              {column}
            </option>
          ))}
        </select>
        <button
          type="button"
          className={chipClass}
          disabled={!ownerColumn}
          onClick={() => onChange(JSON.stringify(ownerOnlyExpression(ownerColumn), null, 2))}
        >
          Owner only
        </button>
        {/* It rewrites the rule around what is there, which would redraw an unfinished field as its last value. */}
        <button type="button" className={chipClass} disabled={pending} onClick={() => onChange(requireSecondStep(value))}>
          Require the second step (MFA)
        </button>
      </div>
      <VisualJsonEditor
        label={label}
        text={value}
        onTextChange={onChange}
        parse={parseTree}
        format={formatTree}
        onPendingChange={reportPending}
        areaProps={{
          id: inputId,
          placeholder: '{ "owner_id": { "_eq": "X-Excalibase-User-Id" } }',
          'aria-invalid': !!error,
          'aria-describedby': error ? `${inputId}-error` : undefined,
        }}
        renderVisual={(tree, write) => <BoolExpVisual tree={tree} columns={columns} onChange={write} />}
      />
      {!error && matchesEveryRowText(value) && (
        <p className="text-xs text-yellow-400" data-testid={`${id}-every-row`}>This rule matches every row.</p>
      )}
      {error && (
        <p id={`${inputId}-error`} className="text-xs text-red-400" data-testid={`${id}-error`}>
          {error}
        </p>
      )}
    </div>
  );
}
