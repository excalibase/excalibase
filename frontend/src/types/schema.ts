import type { StartBackfill } from './backfill';

export interface TableInfo {
  name: string;
  schema: string;
  type: string;
  comment: string | null;
}

export interface ColumnInfo {
  name: string;
  dataType: string;
  nullable: boolean;
  primaryKey: boolean;
  unique: boolean;
  defaultValue: string | null;
  ordinalPosition: number;
  comment: string | null;
  characterMaximumLength: number | null;
  numericPrecision: number | null;
  numericScale: number | null;
}

export interface RelationshipInfo {
  constraintName: string;
  sourceTable: string;
  sourceColumn: string;
  targetTable: string;
  targetColumn: string;
  onDelete: string;
  onUpdate: string;
}

export interface TablePosition {
  id: number;
  projectId: number;
  tableName: string;
  schemaName: string;
  positionX: number;
  positionY: number;
}

// Query execution
export interface ColumnMeta {
  name: string;
  dataType: string;
}

// A statement the checker flags as locking a table or breaking the application (EXC-933).
export interface SqlFinding {
  code: string;
  // A note is said beside the others but never holds a run on its own.
  severity: 'lock' | 'breaking' | 'note';
  message: string;
  statement: number;
  safeSql?: string;
  followUp?: string;
  // GraphQL fields and REST endpoints an API-breaking change touches (EXC-936).
  graphql?: string[];
  rest?: string[];
  // The safe version cannot run inside a transaction block.
  runOutsideTransaction?: boolean;
  // The batched backfill's request for this statement, prefilled; present only while backfills are on (EXC-973).
  backfill?: StartBackfill;
}

export interface QueryResult {
  columns?: ColumnMeta[];
  rows?: unknown[][];
  command?: string;
  affectedRows?: number;
  error?: string;
  // The server kept only the first rows (a row or size cap was reached).
  truncated?: boolean;
  // What the engine does not undo or bound, said by the server (MySQL).
  notice?: string;
  // A page that explains the failure; sent with a lock timeout.
  guide?: string;
  advice?: SqlFinding[];
  // The script with each flagged statement swapped for its safe version.
  safeQuery?: string;
}

// Roles
export interface RoleInfo {
  name: string;
  login: boolean;
  superuser: boolean;
  createDb: boolean;
  createRole: boolean;
  connLimit: number;
  protected?: boolean;
}

// Extensions
export interface ExtensionInfo {
  name: string;
  installedVersion: string | null;
  defaultVersion: string;
  schema: string | null;
  comment: string | null;
  /** Whether this project can remove the installed extension. */
  canDisable: boolean;
}

// Policies (RLS)
export interface PolicyInfo {
  name: string;
  table: string;
  command: string;
  roles: string;
  using: string | null;
  withCheck: string | null;
  permissive: boolean;
}

// Functions
export interface FunctionInfo {
  name: string;
  schema: string;
  language: string;
  returnType: string;
  argTypes: string;
  volatility: string;
  definition: string;
}

// Triggers
export interface TriggerInfo {
  name: string;
  table: string;
  schema: string;
  event: string;
  timing: string;
  forEachRow: boolean;
  function: string;
  enabled: boolean;
}

// Indexes (extended)
export interface IndexInfo {
  name: string;
  tableName: string;
  columns: string[];
  unique: boolean;
  type: string;
}

// PG Types
export interface PgTypeInfo {
  name: string;
  schema: string;
  type: string;
  values: string[];
}

// Row data
export interface RowPolicyNote {
  login: string;
  /** Opens every row to that login: offered only for a table with no policy. */
  sql?: string;
}

export interface RowsResult {
  columns: ColumnMeta[];
  rows: unknown[][];
  totalCount: number;
  // Set on an empty table whose row policies can hide its rows from Studio and the APIs.
  rowPolicy?: RowPolicyNote;
}

// Project advisors (EXC-655): one shape for Postgres and MySQL.
export type AdvisorCategory = 'security' | 'performance';
export type AdvisorLevel = 'error' | 'warning' | 'info';

export interface ProjectAdvisorFinding {
  check: string;
  category: AdvisorCategory;
  level: AdvisorLevel;
  object: string;
  index?: string;
  constraint?: string;
  columns?: string[];
  role?: string;
  operation?: string;
  message: string;
  fixHint: string;
  fixSql?: string;
}

export interface ProjectAdvisorCheck {
  id: string;
  category: AdvisorCategory;
  status: 'ran' | 'not_applicable' | 'unavailable';
  reason?: string;
}

export interface ProjectAdvisorReport {
  engine: 'postgres' | 'mysql';
  findings: ProjectAdvisorFinding[];
  checks: ProjectAdvisorCheck[];
}

// Advisor
export interface AdvisorFinding {
  ruleId: string;
  severity: string;
  category: string;
  title: string;
  description: string;
  table?: string;
  detail?: string;
  fix?: string;
}
