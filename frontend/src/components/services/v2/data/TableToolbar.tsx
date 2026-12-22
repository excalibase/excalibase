import { RefreshCw } from 'lucide-react';
import { cn } from '../../../../utils/cn';
import type { ColumnMeta } from '../../../../types/schema';
import type { ApiBadge } from './apiBadges';

const TONE = { ok: 'border-ok-border bg-ok-surface text-ok-text', warn: 'border-warn-border bg-warn-surface text-warn-text', bad: 'border-bad-border bg-bad-surface text-bad-text' } as const;

export interface SortChoice {
  readonly col: string;
  readonly order: 'asc' | 'desc';
}

interface TableToolbarProps {
  readonly table: string;
  readonly total: number | undefined;
  readonly badges: readonly ApiBadge[];
  readonly columns: readonly ColumnMeta[];
  readonly sort: SortChoice | null;
  readonly selected: number;
  // False for someone who may only read: Insert and Delete stay off, with the reason as their tooltip.
  readonly canWrite: boolean;
  readonly writeReason: string | null;
  readonly refreshing: boolean;
  readonly onSort: (sort: SortChoice | null) => void;
  readonly onRefresh: () => void;
  readonly onColumns: () => void;
  readonly onInsert: () => void;
  readonly onExport: () => void;
  readonly onDelete: () => void;
}

function SortControls({ columns, sort, onSort }: Pick<TableToolbarProps, 'columns' | 'sort' | 'onSort'>) {
  const col = sort?.col ?? '';
  return (
    <span className="flex items-center gap-1.5">
      <select aria-label="Sort by" className="inp !w-28" value={col} onChange={(event) => onSort(event.target.value ? { col: event.target.value, order: sort?.order ?? 'asc' } : null)}>
        <option value="">No sort</option>
        {columns.map((column) => <option key={column.name} value={column.name}>{column.name}</option>)}
      </select>
      <select aria-label="Sort direction" className="inp !w-[4.5rem]" value={sort?.order ?? 'asc'} disabled={!sort} onChange={(event) => sort && onSort({ col: sort.col, order: event.target.value === 'desc' ? 'desc' : 'asc' })}>
        <option value="asc">Asc</option>
        <option value="desc">Desc</option>
      </select>
    </span>
  );
}

// The grid's header: the table, what the API lets through, and the actions. Ticking rows swaps Sort for Export and Delete.
export function TableToolbar(props: TableToolbarProps) {
  const { table, total, badges, selected } = props;
  return (
    <div className="flex flex-wrap items-center gap-2 border-b border-border-primary px-3.5 py-2.5">
      <span className="font-semibold" data-testid="table-title">{table}</span>
      {total !== undefined && <span className="rounded-full border border-border-secondary px-2 py-0.5 text-xs text-text-secondary" data-testid="row-count">{total === 1 ? '1 row' : `${total} rows`}</span>}
      {badges.map((badge) => <span key={badge.label} title={badge.title} className={cn('whitespace-nowrap rounded-full border px-2 py-0.5 text-xs', TONE[badge.tone])}>{badge.label}</span>)}
      <span className="ml-auto flex flex-wrap items-center gap-2">
        {selected > 0 ? (
          <>
            <span className="text-text-secondary" aria-live="polite">{selected} selected</span>
            <button type="button" className="btn" onClick={props.onExport}>Export</button>
            <button type="button" className="dng" onClick={props.onDelete} disabled={!props.canWrite} title={props.writeReason ?? undefined}>Delete</button>
          </>
        ) : (
          <>
            <SortControls columns={props.columns} sort={props.sort} onSort={props.onSort} />
            <button type="button" className="btn" onClick={props.onColumns} data-testid="columns-btn">Columns</button>
            <button type="button" className="ghost" aria-label="Refresh rows" onClick={props.onRefresh} disabled={props.refreshing} data-testid="refresh-rows-btn">
              <RefreshCw className={cn('h-4 w-4', props.refreshing && 'animate-spin')} aria-hidden="true" />
            </button>
          </>
        )}
        <button type="button" className="pri disabled:opacity-60" onClick={props.onInsert} disabled={!props.canWrite} title={props.writeReason ?? undefined} data-testid="insert-row-btn">+ Insert row</button>
      </span>
    </div>
  );
}
