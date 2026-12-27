import { useMemo, useState } from 'react';
import { toast } from 'sonner';
import { useAddColumn, useColumns, useDeleteRow, useDropColumn, useDropTable, useInsertRow, useRows, useUpdateRow } from '../../../../hooks/useSchema';
import { usePermissionDocument } from '../../../../hooks/usePermissions';
import { roleReason, useProjectRole } from '../../../../hooks/useProjectRole';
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
import { RowsHidden } from './RowsHidden';
import { TableFooter } from './TableFooter';
import { TableToolbar, type SortChoice } from './TableToolbar';

interface TableViewProps {
  readonly projectId: string;
  readonly table: string;
  readonly schema: string;
  readonly mysql: boolean;
  readonly onDropped: () => void;
}

// The row being edited is a copy taken when the editor opened, with its number on the page: a refetch cannot change what Save addresses.
type Editing = { readonly kind: 'new' } | { readonly kind: 'edit'; readonly number: number; readonly original: Record<string, string> } | null;

function download(name: string, text: string) {
  const link = Object.assign(document.createElement('a'), { href: URL.createObjectURL(new Blob([text], { type: 'text/csv' })), download: name });
  link.click();
  URL.revokeObjectURL(link.href);
}

// One table: its rows, the row editor beside them, and the actions of the header.
export function TableView({ projectId, table, schema, mysql, onDropped }: TableViewProps) {
  const [page, setPage] = useState(0);
  const [size, setSize] = useState(50);
  const [sort, setSort] = useState<SortChoice | null>(null);
  // Ticked rows are kept by primary key (by position on a table without one, which cannot be deleted from).
  const [selected, setSelected] = useState<ReadonlySet<string>>(new Set());
  const [bulkError, setBulkError] = useState<string | null>(null);
  const [editing, setEditing] = useState<Editing>(null);
  const [drop, setDrop] = useState<DropTarget | null>(null);
  const [bulk, setBulk] = useState(false);
  const [columnsOpen, setColumnsOpen] = useState(false);
  const role = useProjectRole(projectId);
  const { canDevelop } = role;
  // Writes need the Developer role, as the server's rule does; while the role loads they are off and say nothing.
  const writeReason = roleReason(role, 'changing data');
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
  const reset = () => { setSelected(new Set()); setEditing(null); setBulkError(null); };
  const move = (change: () => void) => { change(); reset(); };

  if (rows.isError) {
    return <div className="p-6"><ErrorState title={serverErrorMessage(rows.error, 'The rows could not be loaded')} onRetry={() => void rows.refetch()}>Nothing was changed.</ErrorState></div>;
  }
  const records = (data?.rows ?? []).map((row) => rowRecord(data?.columns ?? [], row));
  const keyOf = (index: number) => (pk ? (records[index]?.[pk] ?? '') : String(index));
  const ticked = (data?.rows ?? []).flatMap((_, index) => (selected.has(keyOf(index)) ? [index] : []));
  const flip = (index: number) => setSelected((current) => { const next = new Set(current); const key = keyOf(index); if (!next.delete(key)) next.add(key); return next; });
  const flipAll = () => setSelected(data && ticked.length < data.rows.length ? new Set(data.rows.map((_, index) => keyOf(index))) : new Set());
  const open = (index: number) => {
    if (pk) setEditing({ kind: 'edit', number: page * size + index + 1, original: records[index] });
    else toast.error('This table has no primary key, so its rows cannot be edited here.');
  };
  const exportRows = () => data && download(`${table}.csv`, csvOf(data.columns, data.rows.filter((_, index) => selected.has(keyOf(index)))));

  const save = (draft: Record<string, string>) => {
    if (editing?.kind === 'new') {
      const values = Object.fromEntries(Object.entries(draft).filter(([, value]) => value !== ''));
      insert.mutate({ tableName: table, data: values }, { onSuccess: reset });
      return;
    }
    if (editing?.kind !== 'edit') return;
    const { original } = editing;
    const patch = rowPatch(columns.data ?? [], original, draft);
    if (Object.keys(patch).length === 0) { reset(); return; }
    update.mutate({ tableName: table, pk: { column: pk, value: original[pk] }, data: patch }, { onSuccess: reset });
  };

  const askBulkDelete = () => {
    if (pk) { setBulkError(null); setBulk(true); return; }
    setBulkError('This table has no primary key, so its rows cannot be deleted here.');
  };

  // One delete per row, stopped at the first failure: what was deleted is unticked, the rest stays ticked.
  const deleteSelected = async () => {
    const keys = [...selected];
    const done = new Set<string>();
    let failure: unknown = null;
    for (const key of keys) {
      try {
        await remove.mutateAsync({ tableName: table, pk: { column: pk, value: key } });
        done.add(key);
      } catch (error) {
        failure = error;
        break;
      }
    }
    setBulk(false);
    setSelected(new Set(keys.filter((key) => !done.has(key))));
    setBulkError(failure ? `${done.size} of ${keys.length} deleted. ${serverErrorMessage(failure, 'The next row could not be deleted')}` : null);
  };

  const confirmDrop = () => {
    if (!drop) return;
    const done = { onSuccess: () => setDrop(null) };
    if (drop.type === 'table') dropTable.mutate({ tableName: table, cascade: true }, { onSuccess: () => { setDrop(null); setColumnsOpen(false); onDropped(); } });
    else if (drop.type === 'column') dropColumn.mutate({ tableName: table, columnName: drop.name }, done);
    else if (drop.pkCol) remove.mutate({ tableName: table, pk: { column: drop.pkCol, value: drop.name } }, { onSuccess: () => { setDrop(null); reset(); } });
  };

  // The grid marks the row the editor was opened on while that row is still where it was.
  const editingIndex = editing?.kind === 'edit' ? records.findIndex((record) => pk && record[pk] === editing.original[pk]) : null;
  const gridBody = () => {
    if (rows.isPending || !data) return <div className="space-y-2 p-4" data-testid="rows-loading"><Skeleton className="h-6 w-1/3" /><Skeleton className="h-4 w-full" /><Skeleton className="h-4 w-4/5" /></div>;
    if (data.rows.length === 0 && data.rowPolicy) return <RowsHidden table={table} note={data.rowPolicy} />;
    if (data.rows.length === 0) {
      return (
        <div className="flex-1 p-8 text-center text-sm text-text-secondary" data-testid="rows-empty">
          <p className="font-medium text-text-primary">No rows in {table} yet</p>
          <p className="mt-1">Use Insert row to add the first one.</p>
        </div>
      );
    }
    return <RowGrid columns={data.columns} rows={data.rows} selected={new Set(ticked)} editing={editingIndex} onOpen={open} onToggle={flip} onToggleAll={flipAll} />;
  };

  return (
    <div className="flex min-w-0 flex-1 flex-col lg:flex-row" data-testid="tables-detail">
      <div className="flex min-w-0 flex-1 flex-col">
        <TableToolbar table={table} total={data?.totalCount} badges={apiBadges(permissions.data, schema, table)}
          columns={data?.columns ?? []} sort={sort} selected={ticked.length} refreshing={rows.isFetching} canWrite={canDevelop} writeReason={writeReason}
          onSort={(next) => move(() => { setSort(next); setPage(0); })} onRefresh={() => void rows.refetch()}
          onColumns={() => setColumnsOpen(true)} onInsert={() => { setSelected(new Set()); setEditing({ kind: 'new' }); }} onExport={exportRows} onDelete={askBulkDelete} />
        {writeReason && <p data-testid="write-reason" className="border-b border-border-primary px-3.5 py-2 text-xs text-text-tertiary">{writeReason}</p>}
        {bulkError && <p role="alert" data-testid="bulk-delete-error" className="border-b border-border-primary px-3.5 py-2 text-xs text-bad-text">{bulkError}</p>}
        {gridBody()}
        <TableFooter page={page} size={size} total={data?.totalCount ?? 0} onPage={(next) => move(() => setPage(next))} onSize={(next) => move(() => { setSize(next); setPage(0); })} />
      </div>
      {editing && columns.data && (
        <RowEditor key={editing.kind === 'new' ? 'new' : editing.original[pk]} mode={editing.kind === 'new' ? 'insert' : 'edit'} title={editing.kind === 'new' ? `Insert row into ${table}` : `Edit row ${editing.number}`}
          columns={columns.data} initial={editing.kind === 'new' ? {} : editing.original}
          saving={insert.isPending || update.isPending} readOnly={!canDevelop} onSave={save} onClose={() => setEditing(null)}
          onDelete={() => editing.kind === 'edit' && setDrop({ type: 'row', name: editing.original[pk], pkCol: pk })} />
      )}
      <ColumnsPanel open={columnsOpen} table={table} columns={columns.data ?? []} mysql={mysql} adding={addColumn.isPending}
        onAdd={(column) => addColumn.mutate({ tableName: table, ...column })} onDropColumn={(name) => setDrop({ type: 'column', name })}
        onDropTable={() => setDrop({ type: 'table', name: table })} onClose={() => setColumnsOpen(false)} canWrite={canDevelop} writeReason={writeReason} />
      <DropConfirm projectId={projectId} table={table} target={drop} onClose={() => setDrop(null)} onConfirm={confirmDrop}
        loading={dropTable.isPending || dropColumn.isPending || remove.isPending} />
      <ConfirmModal open={bulk} onClose={() => setBulk(false)} onConfirm={deleteSelected} destructive loading={remove.isPending}
        title="Delete rows" message={`Delete ${selected.size} selected ${selected.size === 1 ? 'row' : 'rows'} from ${table}? This cannot be undone.`} confirmLabel="Delete rows" />
    </div>
  );
}
