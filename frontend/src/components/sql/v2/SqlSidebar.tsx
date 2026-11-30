import { Clock, Table2, Trash2 } from 'lucide-react';
import type { TableInfo } from '../../../types/schema';

interface SqlSidebarProps {
  readonly tables: readonly TableInfo[] | undefined;
  readonly tablesError: string | null;
  readonly history: readonly string[];
  readonly onPickTable: (name: string) => void;
  readonly onPickHistory: (query: string) => void;
  readonly onClearHistory: () => void;
}

const itemClass = 'flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-left text-sm text-text-secondary hover:bg-surface-hover hover:text-text-primary';

function Heading({ id, children }: { readonly id: string; readonly children: React.ReactNode }) {
  return <h2 id={id} className="mb-1 px-2 text-xs font-semibold uppercase tracking-wide text-text-tertiary">{children}</h2>;
}

function TableList({ tables, tablesError, onPick }: Pick<SqlSidebarProps, 'tables' | 'tablesError'> & { readonly onPick: (name: string) => void }) {
  if (tablesError) return <p role="alert" className="px-2 text-xs text-red-400">{tablesError}</p>;
  if (!tables) return <p className="px-2 text-xs text-text-tertiary">Loading tables...</p>;
  if (tables.length === 0) return <p className="px-2 text-xs text-text-tertiary">No tables yet.</p>;
  return (
    <ul className="max-h-64 overflow-y-auto">
      {tables.map((table) => (
        <li key={`${table.schema}.${table.name}`}>
          <button type="button" className={itemClass} onClick={() => onPick(table.name)} title="Insert a SELECT for this table">
            <Table2 className="h-3.5 w-3.5 shrink-0 text-text-tertiary" aria-hidden="true" />
            <span className="truncate">{table.name}</span>
          </button>
        </li>
      ))}
    </ul>
  );
}

// The editor's left column: the project's tables to start a query from, and what ran before.
export function SqlSidebar({ tables, tablesError, history, onPickTable, onPickHistory, onClearHistory }: SqlSidebarProps) {
  return (
    <aside aria-label="Tables and history" className="space-y-4 lg:w-60 lg:shrink-0">
      <section aria-labelledby="sql-tables-h" className="rounded-xl border border-border-primary bg-surface-card p-2">
        <Heading id="sql-tables-h">Tables</Heading>
        <TableList tables={tables} tablesError={tablesError} onPick={onPickTable} />
      </section>
      <section aria-labelledby="sql-history-h" className="rounded-xl border border-border-primary bg-surface-card p-2">
        <Heading id="sql-history-h">History</Heading>
        {history.length === 0 ? (
          <p className="px-2 text-xs text-text-tertiary">Queries you run appear here.</p>
        ) : (
          <ul className="max-h-64 overflow-y-auto">
            {history.map((query) => (
              <li key={query}>
                <button type="button" className={`${itemClass} font-mono text-xs`} onClick={() => onPickHistory(query)} aria-label={query}>
                  <Clock className="h-3.5 w-3.5 shrink-0 text-text-tertiary" aria-hidden="true" />
                  <span className="truncate">{query}</span>
                </button>
              </li>
            ))}
            <li>
              <button type="button" className={`${itemClass} text-red-400`} onClick={onClearHistory}>
                <Trash2 className="h-3.5 w-3.5" aria-hidden="true" /> Clear history
              </button>
            </li>
          </ul>
        )}
      </section>
    </aside>
  );
}
