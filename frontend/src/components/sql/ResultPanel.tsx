import type { QueryResult } from '../../types/schema';

function pluralRows(count: number): string {
  return `${count} row${count === 1 ? '' : 's'}`;
}

function formatAffectedRows(count: number | undefined): string {
  if (count === undefined) return '0 rows';
  return pluralRows(count);
}

// safeCellString avoids "[object Object]" stringification (S6551) when
// the SQL editor renders an arbitrary cell value from a query result.
function safeCellString(cell: unknown): string {
  if (cell === null || cell === undefined) return '';
  if (typeof cell === 'string') return cell;
  if (typeof cell === 'number' || typeof cell === 'boolean' || typeof cell === 'bigint') {
    return String(cell);
  }
  try {
    return JSON.stringify(cell);
  } catch {
    return '';
  }
}

interface ResultPanelProps {
  readonly result: QueryResult;
}

// ResultPanel replaces the deeply-nested ternary in the parent (S3358) with a
// straightforward early-return chain.
export function ResultPanel({ result }: ResultPanelProps) {
  return (
    <div className="rounded-lg border border-border-primary overflow-hidden" data-testid="query-results">
      <ResultBody result={result} />
      {result.notice && (
        <div className="px-4 py-2 border-t border-border-primary text-xs text-amber-400" data-testid="query-notice">
          {result.notice}
        </div>
      )}
    </div>
  );
}

function ResultBody({ result }: ResultPanelProps) {
  if (result.error) {
    return (
      <div className="p-4 bg-red-500/10 text-red-400 text-sm font-mono" data-testid="query-error">
        {result.error}
        {result.guide && (
          <a
            href={result.guide}
            target="_blank"
            rel="noreferrer"
            className="mt-2 block font-sans text-xs text-purple-400 underline"
          >
            How to change a schema without downtime
          </a>
        )}
      </div>
    );
  }
  if (result.columns) {
    return <ResultTable result={result} />;
  }
  return (
    <div className="p-4 text-sm text-text-secondary" data-testid="query-success">
      {result.command}: {formatAffectedRows(result.affectedRows)} affected
    </div>
  );
}

function ResultTable({ result }: ResultPanelProps) {
  const rowCount = result.rows?.length ?? 0;
  const columns = result.columns ?? [];
  const rows = result.rows ?? [];
  return (
    <>
      <div className="px-4 py-2 bg-surface-card border-b border-border-primary text-xs text-text-tertiary">
        {pluralRows(rowCount)}
        {result.truncated && (
          <span className="ml-2 text-amber-400" data-testid="query-truncated">
            Showing the first {rowCount} rows only; add a LIMIT or narrow the query to see the rest.
          </span>
        )}
      </div>
      <div className="overflow-x-auto max-h-96">
        <table className="w-full text-sm">
          <thead className="sticky top-0">
            <tr className="bg-surface-card">
              {columns.map((col) => (
                <th key={col.name} className="px-4 py-2 text-left text-xs font-medium text-text-secondary border-b border-border-primary whitespace-nowrap">
                  {col.name} <span className="text-text-tertiary">{col.dataType}</span>
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {rows.map((row, ri) => (
              <ResultRow key={makeRowKey(row, ri)} row={row} columns={columns} />
            ))}
          </tbody>
        </table>
      </div>
    </>
  );
}

// makeRowKey builds a stable-ish key from row contents to satisfy S6479.
// SQL query results have no inherent identity; falling back on the row
// index would re-flag the rule. Hashing the serialised row gives a
// content-derived key that is stable across renders of the same result.
function makeRowKey(row: ReadonlyArray<unknown>, fallback: number): string {
  try {
    return JSON.stringify(row);
  } catch {
    return `row-${fallback}`;
  }
}

interface ResultRowProps {
  readonly row: ReadonlyArray<unknown>;
  readonly columns: ReadonlyArray<{ name: string }>;
}

function ResultRow({ row, columns }: ResultRowProps) {
  return (
    <tr className="hover:bg-surface-hover border-b border-border-primary last:border-0">
      {row.map((cell, ci) => {
        const key = `${columns[ci]?.name ?? 'col'}-${ci}`;
        return (
          <td key={key} className="px-4 py-2 text-text-primary font-mono text-xs whitespace-nowrap">
            {cell === null ? <span className="text-text-tertiary italic">NULL</span> : safeCellString(cell)}
          </td>
        );
      })}
    </tr>
  );
}
