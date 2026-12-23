// What a developer copies to reach a project from code. The paths mirror the
// SDK (@excalibase/sdk): it takes the platform's public base URL and the
// project id, and builds every service path itself. Auth's org segment
// defaults to the project id, which auth accepts.

export interface ConnectEndpoints {
  apiUrl: string;
  graphql: string;
  rest: string;
  token: string;
  functions: string;
}

export const sdkInstall = 'npm install @excalibase/sdk graphql-request';

const PLACEHOLDER_TABLE = 'your_table';

// A quoted table name may hold spaces or quotes; both snippets put the path
// inside single quotes, so ' is encoded too.
function tablePath(table: string): string {
  return encodeURIComponent(table).replaceAll("'", '%27');
}

const GRAPHQL_NAME = /^[_A-Za-z]\w*$/;
const EXAMPLE_COLUMNS = 5;

const capitalized = (part: string) => part.charAt(0).toUpperCase() + part.slice(1);

// The engine's name for a table (server-go/internal/graphqlnames): public.order_items is publicOrderItems, and on
// MySQL, where the schema is the project's database, app.order_items is appOrderItems.
export function graphqlName(table: string, schema = 'public'): string {
  const pascal = table.split('_').map(capitalized).join('');
  const prefix = schema.split('_').map((part, i) => (i === 0 ? part.charAt(0).toLowerCase() + part.slice(1) : capitalized(part))).join('');
  return `${prefix}${pascal}`;
}

// The table's rows when its names can be written in GraphQL; otherwise a query every project answers.
function exampleQuery(table?: string, columns: readonly string[] = [], schema?: string): string {
  const fields = columns.filter((column) => GRAPHQL_NAME.test(column)).slice(0, EXAMPLE_COLUMNS);
  if (!table || !GRAPHQL_NAME.test(table) || fields.length === 0) return '{ __typename }';
  return `{ ${graphqlName(table, schema)} { ${fields.join(' ')} } }`;
}

function withoutTrailingSlashes(url: string): string {
  let end = url.length;
  while (end > 0 && url[end - 1] === '/') end -= 1;
  return url.slice(0, end);
}

export function connectEndpoints(apiUrl: string, projectId: string): ConnectEndpoints {
  const base = withoutTrailingSlashes(apiUrl);
  return {
    apiUrl: base,
    graphql: `${base}/${projectId}/graphql`,
    rest: `${base}/${projectId}/api/v1`,
    token: `${base}/auth/${projectId}/${projectId}/token`,
    functions: `${base}/functions/v1/${projectId}`,
  };
}

export function sdkSnippet(apiUrl: string, projectId: string, table: string = PLACEHOLDER_TABLE, key: string = 'esk_pub_...', columns: readonly string[] = [], schema?: string): string {
  const { apiUrl: base } = connectEndpoints(apiUrl, projectId);
  return `import { createClient } from '@excalibase/sdk';

// A publishable key (esk_pub_...) from API Keys. It is safe in pages and
// browser bundles: it only reaches what your API permissions allow.
const PUBLISHABLE_KEY = '${key}';

const db = createClient({
  url: '${base}',
  projectId: '${projectId}',
  key: PUBLISHABLE_KEY,
});

await db.auth.signInWithApiKey();
console.log(await db.graphql.query('${exampleQuery(table, columns, schema)}'));
// A table answers once its API permissions let this role read it.
console.log(await db.rest.get('/${tablePath(table)}?limit=10'));`;
}

export function curlSnippet(apiUrl: string, projectId: string, table: string = PLACEHOLDER_TABLE, key: string = 'esk_pub_...', columns: readonly string[] = [], schema?: string): string {
  const urls = connectEndpoints(apiUrl, projectId);
  return String.raw`KEY='${key}'   # a publishable key from API Keys
TOKEN=$(curl -s -X POST '${urls.token}' \
  -H 'Content-Type: application/json' \
  -d "{\"grant_type\":\"api_key\",\"api_key\":\"$KEY\"}" | jq -r .accessToken)

# REST: one path per table. A table answers once its API permissions
# (Database > Tables > API permissions) let this role read it.
curl -s '${urls.rest}/${tablePath(table)}?limit=10' -H "Authorization: Bearer $TOKEN"

# GraphQL
curl -s -X POST '${urls.graphql}' -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"query":"${exampleQuery(table, columns, schema)}"}'`;
}

export function graphqlSnippet(apiUrl: string, projectId: string, key: string = 'esk_pub_...', table?: string, columns: readonly string[] = [], schema?: string): string {
  const urls = connectEndpoints(apiUrl, projectId);
  return String.raw`KEY='${key}'   # a publishable key from API Keys
TOKEN=$(curl -s -X POST '${urls.token}' \
  -H 'Content-Type: application/json' \
  -d "{\"grant_type\":\"api_key\",\"api_key\":\"$KEY\"}" | jq -r .accessToken)

curl -s -X POST '${urls.graphql}' -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"query":"${exampleQuery(table, columns, schema)}"}'`;
}
