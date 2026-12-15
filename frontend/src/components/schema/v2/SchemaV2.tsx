import { useState } from 'react';
import { Link, useParams } from 'react-router-dom';
import { useQueries } from '@tanstack/react-query';
import { Loader2 } from 'lucide-react';
import { api } from '../../../api/client';
import { useRelationships, useTables } from '../../../hooks/useSchema';
import { serverErrorMessage } from '../../../utils/serverError';
import type { ColumnInfo, RelationshipInfo, TableInfo } from '../../../types/schema';
import { PanelTabs } from '../../services/v2/PanelTabs';
import { SchemaCanvas } from '../SchemaCanvas';
import { SchemaTables, type TableColumns } from './SchemaTables';
import { PAGE_TITLE_CLASS } from '../../ui/v2/pageStyles';

const VIEWS = [
  { key: 'diagram', label: 'Diagram' },
  { key: 'tables', label: 'Tables' },
] as const;

function Alert({ children }: { readonly children: React.ReactNode }) {
  return <p role="alert" className="rounded-lg border border-red-500/30 bg-red-500/10 px-4 py-3 text-sm text-red-400">{children}</p>;
}

// The project's schema: the relationship diagram, or the same facts as a list of tables.
// embedded: inside the database panel's Data tab, which already says where you are.
export function SchemaV2({ embedded = false }: { readonly embedded?: boolean } = {}) {
  const { projectId = '' } = useParams<{ projectId: string }>();
  const [view, setView] = useState<string>('diagram');
  const tables = useTables(projectId);
  const relationships = useRelationships(projectId);
  const columnQueries = useQueries({
    queries: (tables.data ?? []).map((table) => ({
      queryKey: ['schema-columns', projectId, table.name, 'public'],
      queryFn: async () => (await api.get<ColumnInfo[]>(`/schema/${projectId}/tables/${encodeURIComponent(table.name)}/columns`, { params: { schema: 'public' } })).data,
    })),
  });

  const entries: TableColumns[] = (tables.data ?? []).map((table, index) => ({
    table,
    columns: columnQueries[index]?.data,
    error: columnQueries[index]?.error ? serverErrorMessage(columnQueries[index].error, 'The columns could not be loaded') : null,
  }));
  const columnMap = Object.fromEntries(entries.filter((entry) => entry.columns).map((entry) => [entry.table.name, [...(entry.columns ?? [])]]));
  const problems = [
    ...(relationships.error ? [`Relationships: ${serverErrorMessage(relationships.error, 'could not be loaded')}`] : []),
    ...entries.filter((entry) => entry.error).map((entry) => `Columns of ${entry.table.name}: ${entry.error}`),
  ];

  return (
    <div className={embedded ? 'min-w-0 flex-1 space-y-4 p-3.5' : 'space-y-4'} data-testid="schema-page">
      {embedded ? <p className="font-semibold">Schema</p> : (
        <header>
          <h1 className={PAGE_TITLE_CLASS}>Schema</h1>
          <p className="text-sm text-text-secondary">The tables in this project&apos;s database and how they connect.</p>
        </header>
      )}
      {tables.error && <Alert>{serverErrorMessage(tables.error, 'The schema could not be loaded')}</Alert>}
      {tables.isPending && <Loader2 className="mx-auto h-6 w-6 animate-spin text-purple-400" aria-label="Loading schema" />}
      {tables.data?.length === 0 && <Empty projectId={projectId} />}
      {problems.map((problem) => <Alert key={problem}>{problem}</Alert>)}
      {tables.data && tables.data.length > 0 && (
        <PanelTabs label="Schema view" tabs={VIEWS} active={view} onSelect={setView} idPrefix="schema">
          <div className="pt-4">
            {view === 'diagram' ? (
              <Diagram tables={tables.data} columns={columnMap} relationships={relationships.data ?? []} loading={columnQueries.some((query) => query.isPending)} />
            ) : (
              <SchemaTables entries={entries} relationships={relationships.data ?? []} />
            )}
          </div>
        </PanelTabs>
      )}
    </div>
  );
}

interface DiagramProps {
  readonly tables: TableInfo[];
  readonly columns: Record<string, ColumnInfo[]>;
  readonly relationships: RelationshipInfo[];
  readonly loading: boolean;
}

function Diagram({ tables, columns, relationships, loading }: DiagramProps) {
  return (
    <div className="h-[32rem] overflow-hidden rounded-xl border border-border-primary">
      {loading ? (
        <Loader2 className="m-6 h-6 w-6 animate-spin text-purple-400" aria-label="Loading columns" />
      ) : (
        <SchemaCanvas tables={tables} columns={columns} relationships={relationships} positions={[]} />
      )}
    </div>
  );
}

function Empty({ projectId }: { readonly projectId: string }) {
  return (
    <div className="rounded-xl border border-border-primary bg-surface-card p-8 text-center">
      <p className="text-sm text-text-primary">No tables yet.</p>
      <p className="mt-1 text-xs text-text-tertiary">Create tables with SQL and they appear here.</p>
      <Link to={`/project/${projectId}/sql`} className="mt-3 inline-block text-sm text-purple-400 hover:underline">Open the SQL editor</Link>
    </div>
  );
}
