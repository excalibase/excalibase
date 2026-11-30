import type { ColumnInfo, RelationshipInfo, TableInfo } from '../../../types/schema';

export interface TableColumns {
  readonly table: TableInfo;
  readonly columns: readonly ColumnInfo[] | undefined;
  // The server's reason when this table's columns could not be read.
  readonly error: string | null;
}

const badge = 'rounded border border-border-primary px-1.5 py-0.5 text-[11px] text-text-secondary';

function ColumnRows({ columns }: { readonly columns: readonly ColumnInfo[] }) {
  return (
    <tbody>
      {columns.map((column) => (
        <tr key={column.name} className="border-t border-border-primary">
          <td className="py-1.5 pr-3 font-mono text-text-primary">{column.name}</td>
          <td className="py-1.5 pr-3 font-mono text-text-secondary">{column.dataType}</td>
          <td className="py-1.5">
            <span className="flex flex-wrap gap-1">
              {column.primaryKey && <span className={badge}>Primary key</span>}
              {column.unique && !column.primaryKey && <span className={badge}>Unique</span>}
              {column.nullable && <span className={badge}>Nullable</span>}
            </span>
          </td>
        </tr>
      ))}
    </tbody>
  );
}

function TableCard({ entry }: { readonly entry: TableColumns }) {
  const { table, columns, error } = entry;
  return (
    <section aria-label={table.name} className="rounded-xl border border-border-primary bg-surface-card p-4">
      <h3 className="mb-2 text-sm font-semibold text-text-primary">{table.name}</h3>
      {error && <p role="alert" className="text-xs text-red-400">{`Columns of ${table.name}: ${error}`}</p>}
      {!error && !columns && <p className="text-xs text-text-tertiary">Loading columns...</p>}
      {columns && (
        <table className="w-full text-sm">
          <caption className="sr-only">{`Columns of ${table.name}`}</caption>
          <thead className="sr-only"><tr><th>Column</th><th>Type</th><th>Properties</th></tr></thead>
          <ColumnRows columns={columns} />
        </table>
      )}
    </section>
  );
}

function RelationshipList({ relationships }: { readonly relationships: readonly RelationshipInfo[] }) {
  return (
    <section aria-label="Relationships" className="rounded-xl border border-border-primary bg-surface-card p-4">
      <h3 className="mb-2 text-sm font-semibold text-text-primary">Relationships</h3>
      {relationships.length === 0 ? (
        <p className="text-xs text-text-tertiary">No foreign keys.</p>
      ) : (
        <ul className="space-y-1 text-sm">
          {relationships.map((rel) => (
            <li key={rel.constraintName} className="font-mono text-text-secondary">
              {`${rel.sourceTable}.${rel.sourceColumn}`} <span aria-label="references">&rarr;</span> {`${rel.targetTable}.${rel.targetColumn}`}
              <span className="ml-2 text-xs text-text-tertiary">{`on delete ${rel.onDelete}`}</span>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

interface SchemaTablesProps {
  readonly entries: readonly TableColumns[];
  readonly relationships: readonly RelationshipInfo[];
}

// The schema as text: every table with its columns, then the foreign keys. The same facts as the diagram, readable by a screen reader.
export function SchemaTables({ entries, relationships }: SchemaTablesProps) {
  return (
    <div className="space-y-3">
      <div className="grid gap-3 md:grid-cols-2">
        {entries.map((entry) => <TableCard key={entry.table.name} entry={entry} />)}
      </div>
      <RelationshipList relationships={relationships} />
    </div>
  );
}
