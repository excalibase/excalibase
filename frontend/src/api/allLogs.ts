import { api } from './client';
import { appLineTime, databaseLineTime, validTime, type RawLine } from '../utils/logMerge';

// A function's runtime keeps this many console lines per function.
export const FUNCTION_LINES_KEPT = 100;

export interface DatabaseAnswer {
  readonly lines: RawLine[];
  readonly retentionHours?: number;
  readonly notOffered?: string;
}

export interface SourceAnswer {
  readonly lines: RawLine[];
  readonly cutOff?: boolean;
  readonly cursor?: string;
}

interface DatabasePage {
  logs?: string;
  retentionHours?: number;
  notOffered?: string;
}

function databaseLevel(text: string): string | undefined {
  if (text.includes('ERROR')) return 'error';
  return text.includes('WARN') ? 'warn' : undefined;
}

export async function fetchDatabaseLines(
  projectId: string,
  range: { label: string; lines: number },
  term: string,
  signal: AbortSignal,
): Promise<DatabaseAnswer> {
  const params = new URLSearchParams({ lines: String(range.lines), since: range.label });
  if (term) params.set('q', term);
  const { data } = await api.get<DatabasePage>(`/provision/${projectId}/logs?${params.toString()}`, { signal });
  const lines = (data.logs ?? '')
    .split('\n')
    .filter((text) => text.trim() !== '')
    .map((text) => ({ text, timeMs: databaseLineTime(text), level: databaseLevel(text) }));
  return { lines, retentionHours: data.retentionHours, notOffered: data.notOffered };
}

export async function fetchFunctionIds(projectId: string, signal: AbortSignal): Promise<string[]> {
  const { data } = await api.get<{ id: string }[]>(`/projects/${projectId}/functions`, { signal });
  return data.map((fn) => fn.id);
}

export async function fetchFunctionLines(projectId: string, fnId: string, sinceMs: number, signal: AbortSignal): Promise<SourceAnswer> {
  const { data } = await api.get<{ logs?: { level: string; msg: string; ts: number }[] }>(`/projects/${projectId}/functions/${fnId}/logs`, { signal });
  const entries = data.logs ?? [];
  const lines = entries
    .map((entry) => ({ text: entry.msg, level: entry.level, timeMs: validTime(entry.ts) }))
    .filter((line) => line.timeMs === null || line.timeMs >= sinceMs);
  return { lines, cutOff: entries.length >= FUNCTION_LINES_KEPT };
}

export interface AppRef {
  readonly id: string;
  readonly name: string;
}

export async function fetchApps(projectId: string, signal: AbortSignal): Promise<AppRef[]> {
  const { data } = await api.get<{ id: string; name?: string }[]>(`/projects/${projectId}/apps/`, { signal });
  return data.map((app) => ({ id: app.id, name: app.name || app.id }));
}

interface AppPage {
  lines?: { pod?: string; time: string; text: string }[];
  cursor?: string;
}

export interface AppAnswer {
  readonly lines: RawLine[];
  // Only a first read can say it was cut off; a follow read continues from its cursor.
  readonly cutOff?: boolean;
  readonly cursor?: string;
}

// The server's most a tail read returns.
export const APP_TAIL = 1000;

const toLine = (line: { pod?: string; time: string; text: string }): RawLine => ({ text: line.text, pod: line.pod, timeMs: appLineTime(line.time) });

// A read with a cursor is a follow read: the lines after it, oldest first. The first read has none and takes the
// last APP_TAIL lines, which are the newest; a tail read never says "truncated", so a full tail still inside the range is the cut-off.
export async function fetchAppLines(
  projectId: string,
  appId: string,
  sinceMs: number,
  cursor: string | undefined,
  signal: AbortSignal,
): Promise<AppAnswer> {
  const url = `/projects/${projectId}/apps/${appId}/logs`;
  if (cursor) {
    const { data } = await api.get<AppPage>(url, { params: { since: cursor }, signal });
    return { lines: (data.lines ?? []).map(toLine), cursor: data.cursor ?? cursor };
  }
  const { data } = await api.get<AppPage>(url, { params: { tail: APP_TAIL }, signal });
  const raw = (data.lines ?? []).map(toLine);
  const oldest = raw[0]?.timeMs ?? null;
  return {
    lines: raw.filter((line) => line.timeMs === null || line.timeMs >= sinceMs),
    cutOff: raw.length >= APP_TAIL && (oldest === null || oldest >= sinceMs),
    cursor: data.cursor,
  };
}
