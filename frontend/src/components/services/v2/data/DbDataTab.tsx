import { useEffect, useRef, useState } from 'react';
import { useIsPhone } from '../../../layout/v2/MobileNav';
import { useNavigate, useSearchParams } from 'react-router-dom';
import { useTables } from '../../../../hooks/useSchema';
import { roleReason, useProjectRole } from '../../../../hooks/useProjectRole';
import { isMySQLProject } from '../../../../utils/engine';
import { serverErrorMessage } from '../../../../utils/serverError';
import { cn } from '../../../../utils/cn';
import type { DatabaseInstance } from '../../../../types';
import { FirstApiCallGuide } from '../../../api/FirstApiCallGuide';
import { CreateTablePanel } from '../../../tables/CreateTablePanel';
import { ImportRunBanner } from '../../../tables/ImportRunBanner';
import { ImportTablePanel } from '../../../tables/ImportTablePanel';
import { Skeleton } from '../../../ui/Skeleton';
import { LazyPart } from '../../../ui/v2/LazyPart';
import { DocumentApiAccess } from './DocumentApiAccess';
import { DataSidebar } from './DataSidebar';
import { dataSearch, parseDataState } from './dataModel';
import { TableView } from './TableView';
import { lazyPart } from '../../../../utils/lazyPart';

const SqlView = lazyPart<{ readonly embedded?: boolean }>(() => import('../../../sql/v2/SqlEditorV2').then((m) => m.SqlEditorV2));
const SchemaView = lazyPart<{ readonly embedded?: boolean }>(() => import('../../../schema/v2/SchemaV2').then((m) => m.SchemaV2));
const ApiAccessView = lazyPart(() => import('./ApiAccessView').then((m) => m.ApiAccessView));

const NO_TABLES: never[] = [];

// On a phone the table list is above what it opens, so what was picked is scrolled to.
function useShowPicked(picked: string) {
  const viewRef = useRef<HTMLDivElement>(null);
  const phone = useIsPhone();
  const [again, setAgain] = useState(0);
  useEffect(() => {
    if (!phone || !picked) return undefined;
    // A frame later: the panel around this tab scrolls itself into view as it opens.
    const frame = requestAnimationFrame(() => viewRef.current?.scrollIntoView({ block: 'start' }));
    return () => cancelAnimationFrame(frame);
  }, [phone, picked, again]);
  return { viewRef, showAgain: () => setAgain((count) => count + 1) };
}

// The database panel's Data tab (TableEditor board): the tables beside the one that is open, and the SQL editor,
// schema and API access a click away. Which one is open is in the URL.
export function DbDataTab({ project }: { readonly project: DatabaseInstance }) {
  const [params] = useSearchParams();
  const navigate = useNavigate();
  const { view, table } = parseDataState(params);
  const projectId = project.projectId;
  const tables = useTables(projectId);
  const role = useProjectRole(projectId);
  const { canDevelop } = role;
  const [creating, setCreating] = useState(false);
  const [importing, setImporting] = useState(false);
  const mysql = isMySQLProject(project);
  const list = tables.data ?? NO_TABLES;
  const fallbackSchema = mysql ? (project.databaseName ?? '') : 'public';
  const open = view === 'table' && list.some((t) => t.name === table) ? table : '';
  const error = tables.error ? serverErrorMessage(tables.error, 'The tables could not be loaded') : null;
  const picked = view === 'table' ? open : view;
  const { viewRef, showAgain } = useShowPicked(picked);

  const body = () => {
    if (view === 'sql') return <SqlView embedded />;
    if (view === 'schema') return <SchemaView embedded />;
    if (view === 'api') {
      const rules = <ApiAccessView projectId={projectId} tables={list.map((t) => ({ name: t.name, schema: t.schema || fallbackSchema }))} only={table} />;
      return project.documentDb ? <DocumentApiAccess projectId={projectId}>{rules}</DocumentApiAccess> : rules;
    }
    if (open) return <TableView key={open} projectId={projectId} table={open} schema={list.find((t) => t.name === open)?.schema || fallbackSchema} mysql={mysql} onDropped={() => navigate({ search: dataSearch(params, { view: 'table', table: '' }).toString() })} />;
    if (tables.isPending) return <div className="space-y-2 p-4"><Skeleton className="h-6 w-1/3" /><Skeleton className="h-4 w-2/3" /></div>;
    if (list.length === 0 && !error) return <div className="mx-auto w-full max-w-xl p-6"><FirstApiCallGuide projectId={projectId} /></div>;
    return <div className="flex flex-1 items-center justify-center p-8 text-sm text-text-tertiary">Select a table from the list</div>;
  };

  return (
    <div className="-mx-5 -mb-5 -mt-5 flex min-h-[28rem] flex-col text-[13px] md:flex-row md:[min-height:calc(100vh-17rem)]" data-testid="tables-page">
      <DataSidebar tables={list} error={error} view={view} table={open} schemaName={mysql ? (project.databaseName ?? '') : 'public'}
        onPick={showAgain} canWrite={canDevelop} writeReason={roleReason(role, 'changing data')} onNew={() => setCreating(true)} onImport={mysql ? undefined : () => setImporting(true)} />
      {/* Tall enough on a phone for its top to reach the top of the screen while the view is still loading. */}
      <div ref={viewRef} data-testid="data-view" className={cn('flex min-w-0 flex-1 flex-col', picked && 'max-md:min-h-[calc(100dvh-10rem)]')}>
        {!mysql && <ImportRunBanner projectId={projectId} />}
        <LazyPart key={view} fallback={<div className="p-4"><Skeleton className="h-6 w-1/3" /></div>}>{body()}</LazyPart>
      </div>
      <CreateTablePanel open={creating} onClose={() => setCreating(false)} projectId={projectId} canGrantRead={canDevelop} mysql={mysql}
        schema={mysql ? (project.databaseName ?? '') : 'public'} key={mysql ? 'mysql' : 'postgres'} />
      <ImportTablePanel open={importing} onClose={() => setImporting(false)} projectId={projectId} />
    </div>
  );
}
