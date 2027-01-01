import { useId, useState } from 'react';
import { X } from 'lucide-react';
import type { ColumnInfo } from '../../../../types/schema';

interface RowEditorProps {
  readonly mode: 'edit' | 'insert';
  readonly title: string;
  readonly columns: readonly ColumnInfo[];
  readonly initial: Record<string, string>;
  readonly saving: boolean;
  readonly onSave: (draft: Record<string, string>) => void;
  readonly onDelete?: () => void;
  readonly onClose: () => void;
  // Someone who may only read sees the fields and cannot change, save or delete them.
  readonly readOnly?: boolean;
}

// An insert leaves out columns the database numbers itself.
const generated = (column: ColumnInfo) => column.defaultValue?.includes('nextval') === true;

function hint(column: ColumnInfo, mode: 'edit' | 'insert'): string {
  const parts = [column.dataType];
  if (column.primaryKey) parts.push('primary key');
  if (!column.nullable && !column.primaryKey) parts.push('required');
  if (column.primaryKey && mode === 'edit') parts.push('set by the database');
  else if (column.defaultValue) parts.push(`default ${column.defaultValue}`);
  return parts.join(' · ');
}

// The row beside the grid: every column as a field, the primary key fixed.
export function RowEditor({ mode, title, columns, initial, saving, onSave, onDelete, onClose, readOnly = false }: RowEditorProps) {
  const [draft, setDraft] = useState(initial);
  const prefix = useId();
  const shown = mode === 'insert' ? columns.filter((column) => !generated(column)) : columns;
  return (
    <aside aria-label={mode === 'edit' ? 'Edit row' : 'Insert row'} className="flex shrink-0 flex-col border-t border-border-primary bg-surface-card lg:w-[340px] lg:border-l lg:border-t-0" data-testid="row-editor">
      <div className="flex items-center border-b border-border-primary px-4 py-3.5">
        <span className="font-semibold">{title}</span>
        <button type="button" className="ghost ml-auto" aria-label="Close row editor" onClick={onClose}><X className="h-4 w-4" aria-hidden="true" /></button>
      </div>
      <form className="flex flex-1 flex-col gap-3 overflow-y-auto p-4" onSubmit={(event) => { event.preventDefault(); if (!readOnly) onSave(draft); }} id={`${prefix}-form`}>
        {shown.map((column) => {
          const fixed = mode === 'edit' && column.primaryKey;
          return (
            <label key={column.name} className="flex flex-col gap-1.5 text-[13px]">
              {column.name}
              <span className="text-xs text-text-tertiary">{hint(column, mode)}</span>
              <input className="inp scroll-mb-24" value={draft[column.name] ?? ''} disabled={fixed} readOnly={readOnly} placeholder={column.nullable ? 'NULL' : ''}
                onChange={(event) => setDraft((current) => ({ ...current, [column.name]: event.target.value }))} />
            </label>
          );
        })}
      </form>
      {/* The panel can be taller than the window: its buttons stay at the lower edge, over the page's own padding. */}
      <div className="sticky -bottom-4 mt-auto flex gap-2 border-t border-border-primary bg-surface-card px-4 py-3.5">
        {!readOnly && mode === 'edit' && onDelete && <button type="button" className="dng" onClick={onDelete}>Delete row</button>}
        <button type="button" className="btn ml-auto" onClick={onClose}>{readOnly ? 'Close' : 'Cancel'}</button>
        {!readOnly && <button type="submit" form={`${prefix}-form`} className="pri" disabled={saving}>{mode === 'insert' ? 'Insert' : 'Save'}</button>}
      </div>
    </aside>
  );
}
