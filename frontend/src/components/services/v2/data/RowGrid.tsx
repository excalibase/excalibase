import type { ColumnMeta } from '../../../../types/schema';
import { cn } from '../../../../utils/cn';
import { showCell } from './dataModel';

interface RowGridProps {
  readonly columns: readonly ColumnMeta[];
  readonly rows: readonly (readonly unknown[])[];
  readonly selected: ReadonlySet<number>;
  readonly editing: number | null;
  readonly onOpen: (index: number) => void;
  readonly onToggle: (index: number) => void;
  readonly onToggleAll: () => void;
}

// The rows of one page. A click on a row opens it in the editor; the box ticks it for a bulk action.
export function RowGrid({ columns, rows, selected, editing, onOpen, onToggle, onToggleAll }: RowGridProps) {
  const all = rows.length > 0 && selected.size === rows.length;
  return (
    <div className="flex-1 overflow-auto" data-testid="row-grid">
      <table className="w-full border-collapse text-[13px]">
        <thead>
          <tr className="bg-surface-card text-left text-text-tertiary">
            <th className="w-8 px-3 py-[9px]"><input type="checkbox" aria-label="Select all rows" checked={all} onChange={onToggleAll} /></th>
            {columns.map((column) => (
              <th key={column.name} className="whitespace-nowrap px-3 py-[9px] font-medium">{column.name} <span className="text-text-tertiary">{column.dataType}</span></th>
            ))}
          </tr>
        </thead>
        <tbody>
          {rows.map((row, index) => (
            <tr key={index} onClick={() => onOpen(index)} data-testid={`grid-row-${index}`} aria-selected={editing === index}
              className={cn('cursor-pointer border-t border-border-primary hover:bg-surface-hover', editing === index && 'bg-purple-50 dark:bg-purple-950')}>
              <td className="px-3 py-[9px]" onClick={(event) => event.stopPropagation()}>
                <input type="checkbox" aria-label={`Select row ${index + 1}`} checked={selected.has(index)} onChange={() => onToggle(index)} />
              </td>
              {columns.map((column, at) => (
                <td key={column.name} className={cn('whitespace-nowrap px-3 py-[9px]', (row[at] === null || row[at] === undefined) && 'text-text-tertiary')}>
                  {at === 0 ? (
                    <button type="button" onClick={(event) => { event.stopPropagation(); onOpen(index); }} className="max-w-xs truncate text-left">{showCell(row[at])}</button>
                  ) : (
                    <span className="block max-w-xs truncate">{showCell(row[at])}</span>
                  )}
                </td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
