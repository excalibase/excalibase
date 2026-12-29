import { api } from './client';
import { IMPORT_TIMEOUT_MS, PREVIEW_TIMEOUT_MS } from './requestLimits';
import { serverErrorMessage } from '../utils/serverError';
import { formatBytes } from '../utils/formatBytes';
import { holdReload } from '../utils/reloadSafety';

// Studio's table import (EXC-368). The server parses every file itself; this
// module only carries the file, the user's choices and the answers.

export type ImportColumnType =
  | 'text'
  | 'integer'
  | 'bigint'
  | 'numeric'
  | 'boolean'
  | 'date'
  | 'timestamptz'
  | 'uuid'
  | 'jsonb';

export const IMPORT_COLUMN_TYPES: ImportColumnType[] = [
  'text',
  'integer',
  'bigint',
  'numeric',
  'boolean',
  'date',
  'timestamptz',
  'uuid',
  'jsonb',
];

export interface PreviewColumn {
  source: number;
  sourceName: string;
  name: string;
  type: ImportColumnType;
}

export interface ImportLimits {
  maxBytes: number;
  maxXlsxBytes: number;
  maxRows: number;
  maxColumns: number;
}

export async function fetchImportLimits(projectId: string): Promise<ImportLimits> {
  return (await api.get<ImportLimits>(`/schema/${projectId}/import/limits`)).data;
}

// The browser's own check, so a file the plan refuses never uploads. The
// server enforces the same limits itself; this only saves the wait.
export function fileLimitProblem(file: File, limits: ImportLimits | undefined): string | null {
  if (!limits) return null;
  const workbook = file.name.toLowerCase().endsWith('.xlsx');
  const allowed = workbook ? limits.maxXlsxBytes : limits.maxBytes;
  if (file.size <= allowed) return null;
  const kind = workbook ? 'an Excel workbook' : 'a CSV file';
  return `${file.name} is ${formatBytes(file.size)}. Studio imports ${kind} up to ${formatBytes(allowed)}; split it into smaller files.`;
}

export function describeLimits(limits: ImportLimits): string {
  return (
    `Up to ${formatBytes(limits.maxBytes)} and ${limits.maxRows.toLocaleString('en-US')} rows per CSV file, ` +
    `${limits.maxColumns.toLocaleString('en-US')} columns; Excel workbooks up to ${formatBytes(limits.maxXlsxBytes)}.`
  );
}

export interface ImportPreview {
  format: 'csv' | 'xlsx';
  delimiter?: string;
  sheets?: string[];
  sheet?: string;
  hasHeader: boolean;
  columns: PreviewColumn[];
  rows: string[][];
  sampledRows: number;
  limits: ImportLimits;
}

export type ImportSource = { kind: 'file'; file: File } | { kind: 'sheets'; url: string };

export interface ReadSettings {
  hasHeader: boolean;
  delimiter?: string;
  sheet?: string;
}

export interface ImportOptions {
  schema: string;
  table: string;
  mode: 'create' | 'append';
  hasHeader: boolean;
  delimiter?: string;
  sheet?: string;
  columns: Array<{ source: number; name: string; type: ImportColumnType }>;
  primaryKey?: string;
}

export interface RowError {
  line: number;
  column?: string;
  value?: string;
  message: string;
}

export interface ImportResult {
  schema: string;
  table: string;
  mode: string;
  // Unknown when the server that ran the import restarted before it could count.
  rows?: number;
}

// An import that outlasts the server's short wait is answered with its run, which goes on and is read by id.
export interface ImportRun extends ImportResult {
  id: string;
  status: 'RUNNING' | 'COMPLETED' | 'FAILED' | 'UNKNOWN';
  // Set on a run whose request was answered 202 and left it running.
  accepted?: boolean;
  // Set on a run whose answer was lost: until it is settled its rows may already be saved.
  checking?: boolean;
  error?: string;
  rowErrors?: RowError[];
  finishedAt?: string;
}

// How often a running import is read again.
export const IMPORT_POLL_MS = 3000;
// This many reads in a row that fail (about five minutes) end the wait.
const IMPORT_READ_FAILURES = 100;

export async function listImportRuns(projectId: string): Promise<ImportRun[]> {
  return (await api.get<ImportRun[]>(`/schema/${projectId}/import/runs`)).data;
}

// A refusal of the role or a run that is not there will not change by asking again.
const isFinalRefusal = (err: unknown) =>
  [401, 403, 404].includes((err as { response?: { status?: number } }).response?.status ?? 0);

const pause = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms));

// What the panel and the Data tab say while a run whose answer was lost is being checked.
export const checkingSentence = (run: ImportRun) =>
  `Checking whether the import into ${run.schema}.${run.table} was saved. Do not run it again yet.`;

// followImportRun reads a run until it ends, telling onRunning how it stands. A failed one throws the same shape a refused request does.
export async function followImportRun(
  projectId: string,
  started: ImportRun,
  pollMs = IMPORT_POLL_MS,
  onRunning?: (run: ImportRun) => void,
): Promise<ImportResult> {
  let run = started;
  let failures = 0;
  onRunning?.(run);
  while (run.status === 'RUNNING') {
    await pause(pollMs);
    try {
      run = (await api.get<ImportRun>(`/schema/${projectId}/import/runs/${started.id}`)).data;
      failures = 0;
      if (run.status === 'RUNNING') onRunning?.(run);
    } catch (err) {
      failures += 1;
      if (isFinalRefusal(err) || failures >= IMPORT_READ_FAILURES) throw err;
    }
  }
  if (run.status !== 'COMPLETED') {
    throw Object.assign(new Error(run.error), { response: { data: { error: run.error, rowErrors: run.rowErrors } } });
  }
  return { schema: run.schema, table: run.table, mode: run.mode, rows: run.rows };
}

// An import can stream a large file into COPY; the server's own deadline is 15 minutes.

export function buildPreviewForm(file: File, settings: ReadSettings): FormData {
  const form = new FormData();
  form.append('hasHeader', String(settings.hasHeader));
  if (settings.delimiter) form.append('delimiter', settings.delimiter);
  if (settings.sheet) form.append('sheet', settings.sheet);
  form.append('file', file);
  return form;
}

// The server reads the options before a byte of the file, so order matters.
export function buildImportForm(options: ImportOptions, file: File): FormData {
  const form = new FormData();
  form.append('options', JSON.stringify(options));
  form.append('file', file);
  return form;
}

const MULTIPART = { 'Content-Type': 'multipart/form-data' };

export async function previewImport(
  projectId: string,
  source: ImportSource,
  settings: ReadSettings,
): Promise<ImportPreview> {
  const url = `/schema/${projectId}/import/preview`;
  // The shared client defaults to JSON, which axios would turn a form into.
  const config = {
    timeout: PREVIEW_TIMEOUT_MS,
    ...(source.kind === 'file' && { headers: MULTIPART }),
  };
  const body =
    source.kind === 'file'
      ? buildPreviewForm(source.file, settings)
      : { sheetsUrl: source.url, ...settings };
  return (await api.post<ImportPreview>(url, body, config)).data;
}

export async function importTable(
  ...args: Parameters<typeof sendImport>
): Promise<ImportResult> {
  // Not a query mutation, so it holds off the automatic reload itself.
  const done = holdReload();
  try {
    return await sendImport(...args);
  } finally {
    done();
  }
}

async function sendImport(
  projectId: string,
  source: ImportSource,
  options: ImportOptions,
  onProgress?: (percent: number) => void,
  background: { onRunning?: (run: ImportRun) => void; pollMs?: number } = {},
): Promise<ImportResult> {
  const url = `/schema/${projectId}/import`;
  const config = {
    timeout: IMPORT_TIMEOUT_MS,
    ...(source.kind === 'file' && { headers: MULTIPART }),
    onUploadProgress: (event: { loaded: number; total?: number }) => {
      if (onProgress && event.total) onProgress(Math.round((event.loaded / event.total) * 100));
    },
  };
  const body =
    source.kind === 'file'
      ? buildImportForm(options, source.file)
      : { sheetsUrl: source.url, options };
  const answer = await api.post<ImportResult | ImportRun>(url, body, config);
  if (answer.status !== 202) return answer.data;
  return followImportRun(projectId, answer.data as ImportRun, background.pollMs, background.onRunning);
}

// A select permission with no row filter and every column: the table is
// readable by that role through the API (Hasura model, EXC-370).
export async function grantSelect(
  projectId: string,
  schema: string,
  table: string,
  role: 'anon' | 'user',
): Promise<void> {
  await api.put(
    `/provision/${projectId}/permissions/tables/${schema}.${table}/roles/${role}/select`,
    { filter: {}, columns: '*' },
  );
}

export interface ImportFailure {
  message: string;
  rowErrors: RowError[];
}

const TOO_LARGE_TO_UPLOAD = 'The file is too large to upload. Split it into smaller files and import them one at a time.';

export function importErrorOf(err: unknown): ImportFailure {
  const response = (err as { response?: { status?: number; data?: { error?: string; rowErrors?: RowError[] } } })
    .response;
  const data = response?.data;
  if (data?.error) return { message: data.error, rowErrors: data.rowErrors ?? [] };
  if (response?.status === 413) return { message: TOO_LARGE_TO_UPLOAD, rowErrors: [] };
  return { message: serverErrorMessage(err, 'The import failed'), rowErrors: [] };
}

export interface ColumnChoice {
  include: boolean;
  name: string;
  type: ImportColumnType;
}

export interface TargetChoice {
  schema: string;
  table: string;
  mode: 'create' | 'append';
  primaryKey: string;
  columns: ColumnChoice[];
}

export function toImportOptions(preview: ImportPreview, target: TargetChoice): ImportOptions {
  const columns = preview.columns.flatMap((col, i) => {
    const choice = target.columns[i];
    return choice?.include ? [{ source: col.source, name: choice.name, type: choice.type }] : [];
  });
  return {
    schema: target.schema,
    table: target.table,
    mode: target.mode,
    hasHeader: preview.hasHeader,
    delimiter: preview.delimiter,
    sheet: preview.sheet,
    columns,
    primaryKey: target.mode === 'create' && target.primaryKey ? target.primaryKey : undefined,
  };
}

// Mirrors the server's rule so the form can say why before submitting.
export const IDENTIFIER_PATTERN = /^[a-z_][a-z0-9_]{0,62}$/;
