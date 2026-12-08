import { api } from './client';
import { appLineTime, databaseLineTime, validTime, type RawLine } from '../utils/logMerge';

// A function's runtime keeps this many console lines per function.
export const FUNCTION_LINES_KEPT = 100;
export const MAX_APP_PAGES = 3;

export interface DatabaseAnswer {
  readonly lines: RawLine[];
  readonly retentionHours?: number;
  readonly notOffered?: string;
}

export interface SourceAnswer {
  readonly lines: RawLine[];
  readonly cutOff: boolean;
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
  lines?: { time: string; text: string }[];
  cursor?: string;
  truncated?: boolean;
}

// The server answers oldest first and says when newer lines were cut off; ask again from its cursor a few times.
export async function fetchAppLines(projectId: string, appId: string, sinceMs: number, signal: AbortSignal): Promise<SourceAnswer> {
  const lines: RawLine[] = [];
  let since = new Date(sinceMs).toISOString();
  let cutOff = false;
  for (let page = 0; page < MAX_APP_PAGES; page += 1) {
    const { data } = await api.get<AppPage>(`/projects/${projectId}/apps/${appId}/logs`, { params: { since }, signal });
    for (const line of data.lines ?? []) lines.push({ text: line.text, timeMs: appLineTime(line.time) });
    cutOff = data.truncated === true;
    if (!cutOff || !data.cursor || data.cursor === since) break;
    since = data.cursor;
  }
  return { lines, cutOff };
}
