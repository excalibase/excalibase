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
  readonly skipped?: boolean;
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
  // A follow tick's last line: the server answers what is new since it (EXC-1266).
  after?: number,
): Promise<DatabaseAnswer> {
  const params = new URLSearchParams({ lines: String(range.lines), since: range.label });
  if (term) params.set('q', term);
  if (after) params.set('after', String(after));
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
  truncated?: boolean;
}

export interface AppAnswer {
  readonly lines: RawLine[];
  // Only a first read can say it was cut off; a follow read continues from its cursor.
  readonly cutOff?: boolean;
  readonly cursor?: string;
  // A follow read that could not catch up and jumped to the newest lines.
  readonly skipped?: boolean;
}

// The server's most a tail read returns.
export const APP_TAIL = 1000;
// A follow read goes on from its cursor this many pages in one tick before it gives up catching up.
export const MAX_FOLLOW_PAGES = 3;

const toLine = (line: { pod?: string; time: string; text: string }): RawLine => ({ text: line.text, pod: line.pod, timeMs: appLineTime(line.time) });

const inRange = (sinceMs: number) => (line: RawLine) => line.timeMs === null || line.timeMs >= sinceMs;

// The first read has no cursor and takes the last APP_TAIL lines, which are the newest; a tail read never says
// "truncated", so a full tail still inside the range is the cut-off. A follow read has a cursor and takes the lines
// after it, oldest first, and goes on from the new cursor while the server says more follow. Still behind after
// MAX_FOLLOW_PAGES, it jumps to the newest lines and says so.
export async function fetchAppLines(
  projectId: string,
  appId: string,
  sinceMs: number,
  cursor: string | undefined,
  signal: AbortSignal,
): Promise<AppAnswer> {
  const url = `/projects/${projectId}/apps/${appId}/logs`;
  if (cursor) return followAppLines(url, sinceMs, cursor, signal);
  const { data } = await api.get<AppPage>(url, { params: { tail: APP_TAIL }, signal });
  const raw = (data.lines ?? []).map(toLine);
  const oldest = raw[0]?.timeMs ?? null;
  return {
    lines: raw.filter(inRange(sinceMs)),
    cutOff: raw.length >= APP_TAIL && (oldest === null || oldest >= sinceMs),
    cursor: data.cursor,
  };
}

async function followAppLines(url: string, sinceMs: number, start: string, signal: AbortSignal): Promise<AppAnswer> {
  const lines: RawLine[] = [];
  let cursor = start;
  for (let page = 0; page < MAX_FOLLOW_PAGES; page += 1) {
    signal.throwIfAborted();
    const { data } = await api.get<AppPage>(url, { params: { since: cursor, tail: APP_TAIL }, signal });
    lines.push(...(data.lines ?? []).map(toLine));
    cursor = data.cursor ?? cursor;
    if (data.truncated !== true) return { lines, cursor };
  }
  signal.throwIfAborted();
  const { data } = await api.get<AppPage>(url, { params: { tail: APP_TAIL }, signal });
  return { lines: [...lines, ...(data.lines ?? []).map(toLine)].filter(inRange(sinceMs)), cursor: data.cursor ?? cursor, skipped: true };
}
