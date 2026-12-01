import { useState, useMemo, useCallback } from 'react';
import { serverErrorMessage } from '../utils/serverError';
import { Link, useParams } from 'react-router-dom';
import { Plus, Trash2, Table2, Columns3, Download, RefreshCw, ShieldCheck, Upload } from 'lucide-react';
import {
  useTables, useColumns, useDropTable, useAddColumn, useDropColumn,
  useRows, useInsertRow, useUpdateRow, useDeleteRow,
} from '../hooks/useSchema';
import { SidePanel } from '../components/ui/SidePanel';
import { ConfirmModal } from '../components/ui/ConfirmModal';
import { NameLengthHint } from '../components/ui/NameLengthHint';
import { newNameError } from '../utils/names';
import { SkeletonTable } from '../components/ui/Skeleton';
import { DataGrid } from '../components/tables/DataGrid';
import { CreateTablePanel } from '../components/tables/CreateTablePanel';
import { ImportTablePanel } from '../components/tables/ImportTablePanel';
import { csvCell } from '../utils/csvCell';
import { ColumnSchemaView } from '../components/tables/ColumnSchemaView';
import { AccessSummary } from '../components/tables/AccessSummary';
import { usePermissionDocument } from '../hooks/usePermissions';
import { useProjectRole } from '../hooks/useProjectRole';
import { useStudioV2 } from '../hooks/useDeploymentMode';
import { rolesWithSelect, tableKey } from '../utils/permissionModel';
import { useInstance } from '../hooks/useProvisioning';
import { isMySQLProject } from '../utils/engine';
import { columnTypesFor } from '../utils/engineSql';

// Where a new table goes: a MySQL project's tables live in its one database.
function newTableTarget(project: { databaseType?: string; databaseName?: string } | undefined) {
  if (!isMySQLProject(project)) return { mysql: false, schema: 'public', key: 'postgres' };
  return { mysql: true, schema: project?.databaseName ?? '', key: 'mysql' };
}

export function TablesPage() {
  const { enabled: v2 } = useStudioV2();
  const { projectId } = useParams<{ projectId: string }>();
  const pid = projectId ?? '';
  const { data: tables = [], isLoading, error: tablesError } = useTables(pid);
  const { data: project } = useInstance(pid);
  const target = newTableTarget(project);
  const mysql = target.mysql;
  const [selectedTable, setSelectedTable] = useState<string>('');
  const { data: columns = [] } = useColumns(pid, selectedTable);
  const dropTable = useDropTable(pid);
  const addColumn = useAddColumn(pid);
  const dropColumn = useDropColumn(pid);
  const insertRow = useInsertRow(pid);
  const updateRow = useUpdateRow(pid);
  const deleteRow = useDeleteRow(pid);
  // Which roles can read each table through the API (EXC-370). Studio itself
  // reads the tenant database through the control plane's /schema routes,
  // which no API permission governs. The document is Developer+ only.
  const { canDevelop } = useProjectRole(pid);
  const { data: permissionDoc } = usePermissionDocument(pid, canDevelop);

  // Pagination & sorting
  const [page, setPage] = useState(0);
  const [pageSize] = useState(50);
  const [sortCol, setSortCol] = useState<string>('');
  const [sortOrder, setSortOrder] = useState<'asc' | 'desc'>('asc');

  const { data: rowsData, isLoading: rowsLoading, isFetching: rowsFetching, refetch: refetchRows } = useRows(
    pid,
    selectedTable,
    {
      limit: pageSize, offset: page * pageSize,
      sort: sortCol || undefined, order: sortCol ? sortOrder : undefined,
    },
  );

  // View mode
  const [viewMode, setViewMode] = useState<'columns' | 'data'>('data');

  // Panel / modal state
  const [showCreateTable, setShowCreateTable] = useState(false);
  const [showImport, setShowImport] = useState(false);
  const [showAddColumn, setShowAddColumn] = useState(false);
  const [showInsertRow, setShowInsertRow] = useState(false);
  const [dropTarget, setDropTarget] = useState<{ type: 'table' | 'column' | 'row'; name: string; pkCol?: string } | null>(null);

  // Add column form
  const [newColName, setNewColName] = useState('');
  const [newColType, setNewColType] = useState('text');
  const [newColNullable, setNewColNullable] = useState(true);

  // Insert row form
  const [newRowData, setNewRowData] = useState<Record<string, string>>({});

  const pkColumn = useMemo(() => columns.find(c => c.primaryKey)?.name ?? '', [columns]);
  const notNullColumns = useMemo(() => columns.filter(c => !c.nullable).map(c => c.name), [columns]);

  const handleSortChange = useCallback((col: string, order: 'asc' | 'desc') => {
    setSortCol(col);
    setSortOrder(order);
    setPage(0);
  }, []);

  const handleCellEdit = useCallback((tableName: string, pk: string, pkValue: string, columnName: string, value: string | null) => {
    updateRow.mutate({
      tableName,
      pk: { column: pk, value: pkValue },
      data: { [columnName]: value },
    });
  }, [updateRow]);

  const handleDeleteRow = useCallback((pk: string, pkValue: string) => {
    setDropTarget({ type: 'row', name: pkValue, pkCol: pk });
  }, []);

  const handleAddColumn = () => {
    if (!newColName.trim() || !selectedTable || newNameError('Column', newColName)) return;
    addColumn.mutate(
      { tableName: selectedTable, name: newColName.trim(), type: newColType, nullable: newColNullable },
      { onSuccess: () => { setShowAddColumn(false); setNewColName(''); } },
    );
  };

  const handleInsertRow = () => {
    if (!selectedTable) return;
    // A blank field is left out so the column's default (or NULL) applies.
    const data = Object.fromEntries(Object.entries(newRowData).filter(([, value]) => value !== ''));
    insertRow.mutate(
      { tableName: selectedTable, data },
      { onSuccess: () => { setShowInsertRow(false); setNewRowData({}); } },
    );
  };

  const handleDrop = () => {
    if (!dropTarget) return;
    if (dropTarget.type === 'table') {
      dropTable.mutate({ tableName: dropTarget.name, cascade: true }, { onSuccess: () => { setDropTarget(null); setSelectedTable(''); } });
    } else if (dropTarget.type === 'column') {
      dropColumn.mutate({ tableName: selectedTable, columnName: dropTarget.name }, { onSuccess: () => setDropTarget(null) });
    } else if (dropTarget.type === 'row' && dropTarget.pkCol) {
      deleteRow.mutate({ tableName: selectedTable, pk: { column: dropTarget.pkCol, value: dropTarget.name } }, { onSuccess: () => setDropTarget(null) });
    }
  };

  const handleExportCSV = () => {
    if (!rowsData?.rows || !rowsData.columns) return;
    const header = rowsData.columns.map(c => c.name).join(',');
    const rows = rowsData.rows.map(r => r.map(csvCell).join(','));
    const csv = [header, ...rows].join('\n');
    const blob = new Blob([csv], { type: 'text/csv' });
    const a = Object.assign(document.createElement('a'), { href: URL.createObjectURL(blob), download: `${selectedTable}.csv` });
    a.click();
  };

  if (isLoading) return <SkeletonTable rows={8} cols={5} />;

  function getDropModalTitle(): string {
    if (dropTarget?.type === 'table') return 'Drop Table';
    if (dropTarget?.type === 'column') return 'Drop Column';
    return 'Delete Row';
  }

  function getDropModalMessage(): string {
    if (dropTarget?.type === 'table') return `Permanently delete "${dropTarget?.name}" and all data?`;
    if (dropTarget?.type === 'column') return `Remove column "${dropTarget?.name}"?`;
    return `Delete row with ${dropTarget?.pkCol}=${dropTarget?.name}?`;
  }

  const dropModalTitle = getDropModalTitle();
  const dropModalMessage = getDropModalMessage();

  // The phone layout belongs to the new console; with studio_v2 off the page is as it was.
  const rootClass = v2 ? 'flex flex-col gap-4 md:h-[calc(100vh-220px)] md:flex-row' : 'flex gap-4 h-[calc(100vh-220px)]';
  const listClass = v2 ? 'max-h-60 w-full md:max-h-none md:w-64' : 'w-64';
  const detailClass = v2 ? 'min-h-[50vh] min-w-0 md:min-h-0' : '';
  const headerClass = v2 ? 'flex flex-wrap items-center justify-between gap-2' : 'flex items-center justify-between';
  const toolbarClass = v2 ? 'flex flex-wrap items-center gap-1' : 'flex items-center gap-1';

  return (
    <div className={rootClass} data-testid="tables-page">
      {/* Sidebar: table list */}
      <div data-testid="tables-list" className={`${listClass} flex-shrink-0 border border-border-primary rounded-lg bg-surface-card overflow-hidden flex flex-col`}>
        <div className="flex items-center justify-between px-4 py-3 border-b border-border-primary">
          <span className="text-sm font-medium text-text-primary">Tables ({tables.length})</span>
          <div className="flex items-center gap-1">
            {!mysql && (
              <button onClick={() => setShowImport(true)} className="p-1.5 rounded-lg text-purple-400 hover:bg-purple-500/10" data-testid="import-table-btn" title="Import CSV, Excel or Google Sheets">
                <Upload className="w-4 h-4" />
              </button>
            )}
            <button onClick={() => setShowCreateTable(true)} className="p-1.5 rounded-lg text-purple-400 hover:bg-purple-500/10" data-testid="new-table-btn">
              <Plus className="w-4 h-4" />
            </button>
          </div>
        </div>
        <div className="flex-1 overflow-y-auto">
          {tables.map(t => {
            const schema = t.schema || 'public';
            return (
              <div
                key={t.name}
                className={`group w-full flex items-center transition-colors ${selectedTable === t.name ? 'bg-purple-500/10' : 'hover:bg-surface-hover'}`}
              >
                <button
                  onClick={() => { setSelectedTable(t.name); setPage(0); setSortCol(''); }}
                  aria-current={selectedTable === t.name}
                  className={`flex-1 min-w-0 flex items-center gap-2 pl-4 py-2.5 text-sm text-left ${selectedTable === t.name ? 'text-purple-400' : 'text-text-secondary'}`}
                  data-testid={`table-item-${t.name}`}
                >
                  <Table2 className="w-4 h-4 flex-shrink-0" />
                  <span className="truncate">{t.name}</span>
                </button>
                {canDevelop && permissionDoc && (
                  <AccessSummary table={t.name} roles={rolesWithSelect(permissionDoc, tableKey(schema, t.name))} />
                )}
                <Link
                  to={`/project/${pid}/database/tables/${schema}/${t.name}/permissions`}
                  aria-label={`API permissions of ${t.name}`}
                  title={`API permissions of ${schema}.${t.name}`}
                  className="flex-shrink-0 mr-2 p-1.5 rounded-lg text-text-tertiary hover:text-purple-400 hover:bg-purple-500/10"
                  data-testid={`permissions-link-${t.name}`}
                >
                  <ShieldCheck className="w-4 h-4" />
                </Link>
              </div>
            );
          })}
          {tablesError != null && (
            <p data-testid="tables-load-error" role="alert" className="px-4 py-8 text-sm text-red-400 text-center">
              {serverErrorMessage(tablesError, 'The tables could not be loaded')}
            </p>
          )}
          {tablesError == null && tables.length === 0 && <p className="px-4 py-8 text-sm text-text-tertiary text-center">No tables yet</p>}
        </div>
      </div>

      {/* Main content area */}
      <div data-testid="tables-detail" className={`${detailClass} flex-1 border border-border-primary rounded-lg bg-surface-card overflow-hidden flex flex-col`}>
        {selectedTable ? (
          <>
            {/* Header */}
            <div className={`${headerClass} px-4 py-3 border-b border-border-primary`}>
              <div className="flex items-center gap-2">
                <Columns3 className="w-4 h-4 text-purple-400" />
                <span className="text-sm font-medium text-text-primary">{selectedTable}</span>
                {rowsData && <span className="text-xs text-text-tertiary">({rowsData.totalCount} rows)</span>}
              </div>
              <div className={toolbarClass}>
                <button onClick={() => setViewMode('data')} className={`px-2 py-1 text-xs rounded ${viewMode === 'data' ? 'bg-purple-500/10 text-purple-400' : 'text-text-tertiary hover:text-text-primary'}`}>Data</button>
                <button onClick={() => setViewMode('columns')} className={`px-2 py-1 text-xs rounded ${viewMode === 'columns' ? 'bg-purple-500/10 text-purple-400' : 'text-text-tertiary hover:text-text-primary'}`}>Schema</button>
                <div className="w-px h-4 bg-border-primary mx-1" />
                {viewMode === 'data' && (
                  <>
                    <button onClick={() => refetchRows()} disabled={rowsFetching} className="flex items-center gap-1 px-2 py-1 text-xs text-text-tertiary hover:text-text-primary hover:bg-surface-hover rounded disabled:opacity-50" data-testid="refresh-rows-btn" title="Reload rows from the database">
                      <RefreshCw className={`w-3 h-3 ${rowsFetching ? 'animate-spin' : ''}`} /> Refresh
                    </button>
                    <button onClick={() => setShowInsertRow(true)} className="flex items-center gap-1 px-2 py-1 text-xs text-green-400 hover:bg-green-500/10 rounded" data-testid="insert-row-btn">
                      <Plus className="w-3 h-3" /> Row
                    </button>
                    <button onClick={handleExportCSV} className="flex items-center gap-1 px-2 py-1 text-xs text-text-tertiary hover:text-text-primary hover:bg-surface-hover rounded" data-testid="export-csv-btn">
                      <Download className="w-3 h-3" /> CSV
                    </button>
                  </>
                )}
                {viewMode === 'columns' && (
                  <button onClick={() => setShowAddColumn(true)} className="flex items-center gap-1 px-2 py-1 text-xs text-purple-400 hover:bg-purple-500/10 rounded" data-testid="add-column-btn">
                    <Plus className="w-3 h-3" /> Column
                  </button>
                )}
                <button onClick={() => setDropTarget({ type: 'table', name: selectedTable })} className="flex items-center gap-1 px-2 py-1 text-xs text-red-400 hover:bg-red-500/10 rounded" data-testid="drop-table-btn">
                  <Trash2 className="w-3 h-3" /> Drop
                </button>
              </div>
            </div>

            {/* Content */}
            {viewMode === 'data' ? (
              <DataGrid
                rowsData={rowsData}
                rowsLoading={rowsLoading}
                pkColumn={pkColumn}
                notNullColumns={notNullColumns}
                selectedTable={selectedTable}
                sortCol={sortCol}
                sortOrder={sortOrder}
                page={page}
                pageSize={pageSize}
                onSortChange={handleSortChange}
                onPageChange={setPage}
                onCellEdit={handleCellEdit}
                onDeleteRow={handleDeleteRow}
              />
            ) : (
              <div className="flex-1 overflow-auto">
                <ColumnSchemaView columns={columns} onDropColumn={(name) => setDropTarget({ type: 'column', name })} />
              </div>
            )}
          </>
        ) : (
          <div className="flex items-center justify-center h-full text-text-tertiary text-sm">Select a table from the sidebar</div>
        )}
      </div>

      {/* Create Table SidePanel */}
      <CreateTablePanel open={showCreateTable} onClose={() => setShowCreateTable(false)} projectId={pid} canGrantRead={canDevelop}
        mysql={mysql} schema={target.schema} key={target.key} />
      <ImportTablePanel open={showImport} onClose={() => setShowImport(false)} projectId={pid} />

      {/* Add Column SidePanel */}
      <SidePanel open={showAddColumn} onClose={() => setShowAddColumn(false)} title={`Add Column to ${selectedTable}`}
        footer={<button onClick={handleAddColumn} disabled={!newColName.trim() || !!newNameError('Column', newColName) || addColumn.isPending} className="w-full px-4 py-2 bg-purple-500 hover:bg-purple-600 text-white text-sm font-medium rounded-lg disabled:opacity-50" data-testid="add-column-submit">{addColumn.isPending ? 'Adding...' : 'Add Column'}</button>}>
        <div className="space-y-4">
          <div>
            <label htmlFor="col-name-input" className="block text-sm font-medium text-text-secondary mb-1">Name</label>
            <input id="col-name-input" type="text" value={newColName} onChange={e => setNewColName(e.target.value)} className="w-full px-3 py-2 rounded-lg border border-border-primary bg-bg-primary text-text-primary text-sm focus:outline-none focus:ring-2 focus:ring-purple-500" placeholder="e.g. created_at" data-testid="column-name-input" autoFocus />
            <NameLengthHint kind="Column" name={newColName} testId="column-name-count" newName />
          </div>
          <div>
            <label htmlFor="col-type-select" className="block text-sm font-medium text-text-secondary mb-1">Type</label>
            <select id="col-type-select" value={newColType} onChange={e => setNewColType(e.target.value)} className="w-full px-3 py-2 rounded-lg border border-border-primary bg-bg-primary text-text-primary text-sm">
              {columnTypesFor(mysql).map(t => <option key={t} value={t}>{t}</option>)}
            </select>
          </div>
          <label className="flex items-center gap-2 text-sm text-text-secondary"><input type="checkbox" checked={newColNullable} onChange={e => setNewColNullable(e.target.checked)} className="rounded" /> Nullable</label>
        </div>
      </SidePanel>

      {/* Insert Row SidePanel */}
      <SidePanel open={showInsertRow} onClose={() => setShowInsertRow(false)} title={`Insert Row into ${selectedTable}`}
        footer={<button onClick={handleInsertRow} disabled={insertRow.isPending} className="w-full px-4 py-2 bg-green-500 hover:bg-green-600 text-white text-sm font-medium rounded-lg disabled:opacity-50" data-testid="insert-row-submit">{insertRow.isPending ? 'Inserting...' : 'Insert Row'}</button>}>
        <div className="space-y-3">
          {columns.filter(c => !c.defaultValue?.includes('nextval')).map(col => (
            <div key={col.name}>
              <label htmlFor={`insert-col-${col.name}`} className="block text-xs font-medium text-text-secondary mb-1">{col.name} <span className="text-text-tertiary">({col.dataType})</span></label>
              <input id={`insert-col-${col.name}`} type="text" value={newRowData[col.name] ?? ''} onChange={e => setNewRowData(prev => ({ ...prev, [col.name]: e.target.value }))}
                className="w-full px-3 py-2 rounded-lg border border-border-primary bg-bg-primary text-text-primary text-sm font-mono focus:outline-none focus:ring-2 focus:ring-purple-500"
                placeholder={col.nullable ? 'NULL' : 'required'} />
            </div>
          ))}
        </div>
      </SidePanel>

      {/* Drop Confirm */}
      <ConfirmModal
        open={!!dropTarget} onClose={() => setDropTarget(null)} onConfirm={handleDrop}
        title={dropModalTitle}
        message={dropModalMessage}
        confirmText={dropTarget?.type === 'table' ? dropTarget?.name : undefined}
        confirmLabel={dropTarget?.type === 'row' ? 'Delete' : 'Drop'}
        destructive loading={dropTable.isPending || dropColumn.isPending || deleteRow.isPending}
      />
    </div>
  );
}
