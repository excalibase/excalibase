import { Link, useSearchParams } from 'react-router-dom';
import type { TableInfo } from '../../../../types/schema';
import { cn } from '../../../../utils/cn';
import { dataSearch, type DataView } from './dataModel';

interface DataSidebarProps {
  readonly tables: readonly TableInfo[];
  readonly error: string | null;
  readonly view: DataView;
  readonly table: string;
  readonly schemaName: string;
  readonly onNew: () => void;
  // A table or a tool was tapped, also the one already open.
  readonly onPick?: () => void;
  readonly onImport?: () => void;
  // False for someone who may only read: a new table and an import stay off, with the reason shown.
  readonly canWrite: boolean;
  readonly writeReason: string | null;
}

const link = 'rounded-md px-2.5 py-[7px] text-text-secondary hover:text-text-primary';
const linkOn = 'rounded-md bg-surface-hover px-2.5 py-[7px] text-text-primary';

// The Data tab's left column: the schema's tables, then the three other views.
export function DataSidebar({ tables, error, view, table, schemaName, onNew, onImport, onPick, canWrite, writeReason }: DataSidebarProps) {
  const [params] = useSearchParams();
  const to = (next: { view: DataView; table: string }) => ({ search: dataSearch(params, next).toString() });
  const count = tables.length === 1 ? '1 table' : `${tables.length} tables`;
  return (
    <aside aria-label="Tables" className="flex shrink-0 flex-col gap-1 border-b border-border-primary p-3 md:w-[200px] md:border-b-0 md:border-r" data-testid="tables-list">
      <div className="flex items-center justify-between">
        <span className="whitespace-nowrap text-xs text-text-tertiary">{schemaName} · {count}</span>
        <button type="button" className="ghost !min-h-7 !px-1.5 !py-0.5" onClick={onNew} disabled={!canWrite} title={writeReason ?? undefined} data-testid="new-table-btn">+ New</button>
      </div>
      {writeReason && <p data-testid="sidebar-write-reason" className="px-0.5 text-xs text-text-tertiary">{writeReason}</p>}
      <div className="flex max-h-60 flex-col gap-0.5 overflow-y-auto md:max-h-none">
        {tables.map((t) => (
          <Link key={t.name} onClick={onPick} to={to({ view: 'table', table: t.name })} aria-current={view === 'table' && table === t.name ? 'page' : undefined}
            className={view === 'table' && table === t.name ? linkOn : link} data-testid={`table-item-${t.name}`}>
            {t.name}
          </Link>
        ))}
      </div>
      {error && <p role="alert" data-testid="tables-load-error" className="px-2 text-xs text-bad-text">{error}</p>}
      {!error && tables.length === 0 && <p className="px-2 text-xs text-text-tertiary">No tables yet</p>}
      <nav aria-label="Database tools" className="mt-2 flex flex-col gap-1 border-t border-border-primary pt-2.5">
        {onImport && <button type="button" className={cn(link, 'text-left')} onClick={onImport} disabled={!canWrite} title={writeReason ?? undefined} data-testid="import-table-btn">Import CSV or sheet</button>}
        {([['sql', 'SQL editor'], ['schema', 'Schema'], ['api', 'API access']] as const).map(([key, label]) => (
          <Link key={key} onClick={onPick} to={to({ view: key, table: '' })} aria-current={view === key ? 'page' : undefined} className={cn(view === key ? linkOn : link)}>
            {label}
          </Link>
        ))}
      </nav>
    </aside>
  );
}
