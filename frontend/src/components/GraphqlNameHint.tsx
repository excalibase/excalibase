import { graphqlName } from '../utils/connectSnippets';

// The two APIs name a table differently, which otherwise reads as a permission problem.
export function GraphqlNameHint({ table, schema }: { readonly table: string | undefined; readonly schema?: string }) {
  if (!table) return null;
  return (
    <p data-testid="graphql-name-hint" className="text-xs text-text-secondary">
      GraphQL calls the table {table} <code>{graphqlName(table, schema)}</code> (the schema name comes first). REST calls it <code>{table}</code>.
    </p>
  );
}
