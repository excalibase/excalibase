import { useMemo, useState } from 'react';
import { toast } from 'sonner';
import { useAddColumn, useColumns, useDeleteRow, useDropColumn, useDropTable, useInsertRow, useRows, useUpdateRow } from '../../../../hooks/useSchema';
import { usePermissionDocument } from '../../../../hooks/usePermissions';
import { useProjectRole } from '../../../../hooks/useProjectRole';
import { serverErrorMessage } from '../../../../utils/serverError';
import { ConfirmModal } from '../../../ui/ConfirmModal';
import { DropConfirm, type DropTarget } from '../../../tables/DropConfirm';
import { ErrorState } from '../../../ui/v2/ErrorState';
import { Skeleton } from '../../../ui/Skeleton';
import { apiBadges } from './apiBadges';
import { ColumnsPanel } from './ColumnsPanel';
import { csvOf, rowPatch, rowRecord } from './dataModel';
import { RowEditor } from './RowEditor';
import { RowGrid } from './RowGrid';
import { TableFooter } from './TableFooter';
import { TableToolbar, type SortChoice } from './TableToolbar';

interface TableViewProps {
  readonly projectId: string;
  readonly table: string;
  readonly mysql: boolean;
  readonly onDropped: () => void;
}

type Editing = number | 'new' | null;

function download(name: string, text: string) {
  const link = Object.assign(document.createElement('a'), { href: URL.createObjectURL(new Blob([text], { type: 'text/csv' })), download: name });
  link.click();
  URL.revokeObjectURL(link.href);
}

// One table: its rows, the row editor beside them, and the actions of the header.
export function TableView({ projectId, table, mysql, onDropped }: TableViewProps) {
  const [page, setPage] = useState(0);
  const [size, setSize] = useState(50);
  const [sort, setSort] = useState<SortChoice | null>(null);
  const [selected, setSelected] = useState<ReadonlySet<number>>(new Set());
  const [editing, setEditing] = useState<Editing>(null);
  const [drop, setDrop] = useState<DropTarget | null>(null);
  const [bulk, setBulk] = useState(false);
  const [columnsOpen, setColumnsOpen] = useState(false);
  const { canDevelop } = useProjectRole(projectId);
  const permissions = usePermissionDocument(projectId, canDevelop);
  const columns = useColumns(projectId, table);
  const rows = useRows(projectId, table, { limit: size, offset: page * size, sort: sort?.col, order: sort?.order });
  const insert = useInsertRow(projectId);
  const update = useUpdateRow(projectId);
  const remove = useDeleteRow(projectId);
  const addColumn = useAddColumn(projectId);
  const dropColumn = useDropColumn(projectId);
  const dropTable = useDropTable(projectId);
  const pk = useMemo(() => columns.data?.find((column) => column.primaryKey)?.name ?? '', [columns.data]);
  const data = rows.data;
  const reset = () => { setSelected(new Set()); setEditing(null); };
  const move = (change: () => void) => { change(); reset(); };

  if (rows.isError) {
    return <div className="p-6"><ErrorState title={serverErrorMessage(rows.error, 'The rows could not be loaded')} onRetry={() => void rows.refetch()}>Nothing was changed.</ErrorState></div>;
  }
  const pkOf = (index: number) => rowRecord(data?.columns ?? [], data?.rows[index] ?? [])[pk] ?? '';
  const flip = (index: number) => setSelected((current) => { const next = new Set(current); if (!next.delete(index)) next.add(index); return next; });
  const flipAll = () => setSelected((current) => (data && current.size < data.rows.length ? new Set(data.rows.keys()) : new Set()));
  const open = (index: number) => {
    if (pk) setEditing(index);
    else toast.error('This table has no primary key, so its rows cannot be edited here.');
  };
  const exportRows = () => data && download(`${table}.csv`, csvOf(data.columns, data.rows.filter((_, index) => selected.has(index))));

  const save = (draft: Record<string, string>) => {
    if (editing === 'new') {
      const values = Object.fromEntries(Object.entries(draft).filter(([, value]) => value !== ''));
      insert.mutate({ tableName: table, data: values }, { onSuccess: reset });
      return;
    }
    const original = rowRecord(data?.columns ?? [], data?.rows[editing ?? 0] ?? []);
    const patch = rowPatch(columns.data ?? [], original, draft);
    if (Object.keys(patch).length === 0) { reset(); return; }
    update.mutate({ tableName: table, pk: { column: pk, value: original[pk] }, data: patch }, { onSuccess: reset });
  };

  const deleteSelected = async () => {
    const values = [...selected].map(pkOf);
    try {
      for (const value of values) await remove.mutateAsync({ tableName: table, pk: { column: pk, value } });
    } finally {
      setBulk(false);
      reset();
    }
  };

  const confirmDrop = () => {
    if (!drop) return;
    const done = { onSuccess: () => setDrop(null) };
    if (drop.type === 'table') dropTable.mutate({ tableName: table, cascade: true }, { onSuccess: () => { setDrop(null); setColumnsOpen(false); onDropped(); } });
    else if (drop.type === 'column') dropColumn.mutate({ tableName: table, columnName: drop.name }, done);
    else if (drop.pkCol) remove.mutate({ tableName: table, pk: { column: drop.pkCol, value: drop.name } }, { onSuccess: () => { setDrop(null); reset(); } });
  };

  const gridBody = () => {
    if (rows.isPending || !data) return <div className="space-y-2 p-4" data-testid="rows-loading"><Skeleton className="h-6 w-1/3" /><Skeleton className="h-4 w-full" /><Skeleton className="h-4 w-4/5" /></div>;
    if (data.rows.length === 0) {
      return (
        <div className="flex-1 p-8 text-center text-sm text-text-secondary" data-testid="rows-empty">
          <p className="font-medium text-text-primary">No rows in {table} yet</p>
          <p className="mt-1">Use Insert row to add the first one.</p>
        </div>
      );
    }
    return <RowGrid columns={data.columns} rows={data.rows} selected={selected} editing={typeof editing === 'number' ? editing : null} onOpen={open} onToggle={flip} onToggleAll={flipAll} />;
  };

  return (
    <div className="flex min-w-0 flex-1 flex-col lg:flex-row" data-testid="tables-detail">
      <div className="flex min-w-0 flex-1 flex-col">
        <TableToolbar table={table} total={data?.totalCount} badges={apiBadges(permissions.data, 'public', table)}
          columns={data?.columns ?? []} sort={sort} selected={selected.size} refreshing={rows.isFetching}
          onSort={(next) => move(() => { setSort(next); setPage(0); })} onRefresh={() => void rows.refetch()}
          onColumns={() => setColumnsOpen(true)} onInsert={() => { setSelected(new Set()); setEditing('new'); }} onExport={exportRows} onDelete={() => setBulk(true)} />
        {gridBody()}
        <TableFooter page={page} size={size} total={data?.totalCount ?? 0} onPage={(next) => move(() => setPage(next))} onSize={(next) => move(() => { setSize(next); setPage(0); })} />
      </div>
      {editing !== null && columns.data && (
        <RowEditor key={editing} mode={editing === 'new' ? 'insert' : 'edit'} title={editing === 'new' ? `Insert row into ${table}` : `Edit row ${page * size + editing + 1}`}
          columns={columns.data} initial={editing === 'new' ? {} : rowRecord(data?.columns ?? [], data?.rows[editing] ?? [])}
          saving={insert.isPending || update.isPending} onSave={save} onClose={() => setEditing(null)}
          onDelete={() => setDrop({ type: 'row', name: pkOf(editing as number), pkCol: pk })} />
      )}
      <ColumnsPanel open={columnsOpen} table={table} columns={columns.data ?? []} mysql={mysql} adding={addColumn.isPending}
        onAdd={(column) => addColumn.mutate({ tableName: table, ...column })} onDropColumn={(name) => setDrop({ type: 'column', name })}
        onDropTable={() => setDrop({ type: 'table', name: table })} onClose={() => setColumnsOpen(false)} />
      <DropConfirm projectId={projectId} table={table} target={drop} onClose={() => setDrop(null)} onConfirm={confirmDrop}
        loading={dropTable.isPending || dropColumn.isPending || remove.isPending} />
      <ConfirmModal open={bulk} onClose={() => setBulk(false)} onConfirm={deleteSelected} destructive loading={remove.isPending}
        title="Delete rows" message={`Delete ${selected.size} selected ${selected.size === 1 ? 'row' : 'rows'} from ${table}? This cannot be undone.`} confirmLabel="Delete rows" />
    </div>
  );
}
