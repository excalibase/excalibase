import { useState } from 'react';
import { SidePanel } from '../../../ui/SidePanel';
import { ColumnSchemaView } from '../../../tables/ColumnSchemaView';
import { NameLengthHint } from '../../../ui/NameLengthHint';
import { newNameError } from '../../../../utils/names';
import { columnTypesFor } from '../../../../utils/engineSql';
import type { ColumnInfo } from '../../../../types/schema';

interface ColumnsPanelProps {
  readonly open: boolean;
  readonly table: string;
  readonly columns: readonly ColumnInfo[];
  readonly mysql: boolean;
  readonly adding: boolean;
  readonly onAdd: (column: { name: string; type: string; nullable: boolean }) => void;
  readonly onDropColumn: (name: string) => void;
  readonly onDropTable: () => void;
  readonly onClose: () => void;
  // False for someone who may only read: the columns are listed, nothing can be added or dropped.
  readonly canWrite: boolean;
  readonly writeReason: string | null;
}

// The table's columns: add one, drop one, or drop the table. The grid's own toolbar stays as the canvas draws it.
export function ColumnsPanel({ open, table, columns, mysql, adding, onAdd, onDropColumn, onDropTable, onClose, canWrite, writeReason }: ColumnsPanelProps) {
  const [name, setName] = useState('');
  const [type, setType] = useState('text');
  const [nullable, setNullable] = useState(true);
  const problem = newNameError('Column', name);
  const submit = () => {
    if (!name.trim() || problem) return;
    onAdd({ name: name.trim(), type, nullable });
    setName('');
  };
  return (
    <SidePanel open={open} onClose={onClose} title={`Columns of ${table}`} width="w-[28rem]">
      <div className="space-y-5">
        <ColumnSchemaView columns={[...columns]} onDropColumn={canWrite ? onDropColumn : undefined} />
        {!canWrite && writeReason && <p data-testid="columns-write-reason" className="text-xs text-text-tertiary">{writeReason}</p>}
        {canWrite && (
          <>
            <form className="space-y-3 border-t border-border-primary pt-4" onSubmit={(event) => { event.preventDefault(); submit(); }}>
              <label className="flex flex-col gap-1.5 text-[13px]">Column name
                <input className="inp" value={name} onChange={(event) => setName(event.target.value)} placeholder="e.g. created_at" data-testid="column-name-input" />
                <NameLengthHint kind="Column" name={name} testId="column-name-count" newName />
              </label>
              <label className="flex flex-col gap-1.5 text-[13px]">Type
                <select className="inp" value={type} onChange={(event) => setType(event.target.value)}>
                  {columnTypesFor(mysql).map((t) => <option key={t} value={t}>{t}</option>)}
                </select>
              </label>
              <label className="flex items-center gap-2 text-[13px]"><input type="checkbox" checked={nullable} onChange={(event) => setNullable(event.target.checked)} /> Nullable</label>
              <button type="submit" className="pri" disabled={!name.trim() || !!problem || adding} data-testid="add-column-submit">{adding ? 'Adding…' : 'Add column'}</button>
            </form>
            <div className="border-t border-border-primary pt-4">
              <button type="button" className="dng" onClick={onDropTable} data-testid="drop-table-btn">Drop table</button>
            </div>
          </>
        )}
      </div>
    </SidePanel>
  );
}
