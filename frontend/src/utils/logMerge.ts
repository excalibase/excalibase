export type LogSourceKind = 'database' | 'function' | 'app';

export interface LogLine {
  readonly key: string;
  readonly sourceId: string;
  readonly sourceName: string;
  readonly timeMs: number | null;
  readonly level?: string;
  readonly text: string;
}

// What a source hands over before it has a key.
export interface RawLine {
  readonly timeMs: number | null;
  readonly level?: string;
  readonly text: string;
}

export const MAX_KEPT_LINES = 3000;

const ZONED_ISO = /^(\d{4}-\d{2}-\d{2})[ T](\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?)\s?(Z|UTC|[+-]\d{2}(?::?\d{2})?)/;
const JSON_TIME_KEYS = ['ts', 'time', 'timestamp'] as const;
const MAX_JSON_LINE = 4000;
// Epoch seconds below this, epoch milliseconds above.
const SECONDS_LIMIT = 1e11;

// A real log time is a finite instant after 1970; anything else is "no time".
export function validTime(timeMs: number | null | undefined): number | null {
  return typeof timeMs === 'number' && Number.isFinite(timeMs) && timeMs > 0 ? timeMs : null;
}

// Only a time the line states with a zone counts; a guessed zone would put the line at the wrong hour.
function parseZoned(value: string): number | null {
  const match = ZONED_ISO.exec(value.trim());
  if (!match) return null;
  let zone = match[3].toUpperCase() === 'UTC' ? 'Z' : match[3];
  if (/^[+-]\d{2}$/.test(zone)) zone += ':00';
  if (/^[+-]\d{4}$/.test(zone)) zone = `${zone.slice(0, 3)}:${zone.slice(3)}`;
  return validTime(Date.parse(`${match[1]}T${match[2]}${zone}`));
}

function jsonTime(text: string): number | null {
  if (!text.startsWith('{') || text.length > MAX_JSON_LINE) return null;
  let parsed: unknown;
  try {
    parsed = JSON.parse(text);
  } catch {
    return null;
  }
  if (typeof parsed !== 'object' || parsed === null) return null;
  for (const name of JSON_TIME_KEYS) {
    const value = (parsed as Record<string, unknown>)[name];
    if (typeof value === 'number') return validTime(value < SECONDS_LIMIT ? value * 1000 : value);
    if (typeof value === 'string') {
      const time = parseZoned(value);
      if (time !== null) return time;
    }
  }
  return null;
}

// The database answers plain text with no separate time, so a line has one only when its own text states it.
export function databaseLineTime(text: string): number | null {
  return parseZoned(text) ?? jsonTime(text);
}

export function appLineTime(value: string | null | undefined): number | null {
  return typeof value === 'string' && /(?:Z|[+-]\d{2}:?\d{2})$/i.test(value) ? validTime(Date.parse(value)) : null;
}

// The same time and text twice in one answer are two lines; the same pair in a later answer is the same line again.
export function keyLines(sourceId: string, lines: readonly RawLine[]): { key: string; line: RawLine }[] {
  const seen = new Map<string, number>();
  return lines.map((line) => {
    const base = `${sourceId}|${line.timeMs ?? ''}|${line.text}`;
    const count = seen.get(base) ?? 0;
    seen.set(base, count + 1);
    return { key: `${base}|${count}`, line };
  });
}

// A new store with the incoming lines added; a line already held has the same key, so it is not doubled, the oldest go past the cap.
export function addLines(
  held: ReadonlyMap<string, LogLine>,
  sourceId: string,
  sourceName: string,
  incoming: readonly RawLine[],
  cap: number = MAX_KEPT_LINES,
): Map<string, LogLine> {
  const next = new Map(held);
  for (const { key, line } of keyLines(sourceId, incoming)) {
    next.set(key, { key, sourceId, sourceName, timeMs: validTime(line.timeMs), level: line.level, text: line.text });
  }
  const over = next.size - cap;
  if (over <= 0) return next;
  const oldestFirst = [...next.values()].sort(byTime);
  for (const line of oldestFirst.slice(0, over)) next.delete(line.key);
  return next;
}

function byTime(a: LogLine, b: LogLine): number {
  return (a.timeMs ?? 0) - (b.timeMs ?? 0);
}

// Timed lines oldest to newest (equal times keep the order they arrived in); lines with no time are kept apart.
export function orderLines(held: ReadonlyMap<string, LogLine>): { timed: LogLine[]; untimed: LogLine[] } {
  const all = [...held.values()];
  return {
    timed: all.filter((line) => line.timeMs !== null).sort(byTime),
    untimed: all.filter((line) => line.timeMs === null),
  };
}

export function matchesText(line: LogLine, term: string): boolean {
  return term === '' || line.text.toLowerCase().includes(term.toLowerCase());
}
