import type { ColumnInfo, ColumnMeta } from '../../../../types/schema';
import { csvCell } from '../../../../utils/csvCell';

// Inside the database panel's Data tab: which view is open and which table.
// Both live in the URL next to the panel's own parameters.

export type DataView = 'table' | 'sql' | 'schema' | 'api';

const VIEWS: readonly DataView[] = ['table', 'sql', 'schema', 'api'];

export interface DataState {
  readonly view: DataView;
  readonly table: string;
}

export function parseDataState(params: URLSearchParams): DataState {
  const asked = params.get('view');
  const view = VIEWS.find((candidate) => candidate === asked) ?? 'table';
  // API access can be opened on one table; the other views have none.
  return { view, table: view === 'table' || view === 'api' ? (params.get('table') ?? '') : '' };
}

export function dataSearch(current: URLSearchParams, next: DataState): URLSearchParams {
  const search = new URLSearchParams(current);
  search.delete('view');
  search.delete('table');
  const keepsTable = next.view === 'table' || next.view === 'api';
  if (next.view !== 'table') search.set('view', next.view);
  if (keepsTable && next.table) search.set('table', next.table);
  return search;
}

export function pageRange(page: number, size: number, total: number): string {
  if (total === 0) return '0 of 0';
  return `${page * size + 1}–${Math.min((page + 1) * size, total)} of ${total}`;
}

function text(value: unknown): string {
  if (typeof value === 'string') return value;
  if (typeof value === 'number' || typeof value === 'boolean' || typeof value === 'bigint') return String(value);
  return JSON.stringify(value) ?? '';
}

// How a cell reads in the grid.
export const showCell = (value: unknown): string => (value === null || value === undefined ? 'NULL' : text(value));

// A row as the editor holds it: every value as text, a missing one empty.
export function rowRecord(columns: readonly ColumnMeta[], row: readonly unknown[]): Record<string, string> {
  return Object.fromEntries(columns.map((column, index) => [column.name, row[index] === null || row[index] === undefined ? '' : text(row[index])]));
}

const TEXT_TYPES = /char|text|uuid|json|citext|enum|set/i;

// What to save: the changed columns only, never the primary key. An emptied
// column that is not text and may be NULL is set to NULL.
export function rowPatch(columns: readonly ColumnInfo[], original: Record<string, string>, draft: Record<string, string>): Record<string, string | null> {
  const patch: Record<string, string | null> = {};
  for (const column of columns) {
    if (column.primaryKey || draft[column.name] === original[column.name]) continue;
    const emptied = draft[column.name] === '';
    patch[column.name] = emptied && column.nullable && !TEXT_TYPES.test(column.dataType) ? null : draft[column.name];
  }
  return patch;
}

export function csvOf(columns: readonly ColumnMeta[], rows: readonly (readonly unknown[])[]): string {
  return [columns.map((column) => column.name).join(','), ...rows.map((row) => row.map(csvCell).join(','))].join('\n');
}
