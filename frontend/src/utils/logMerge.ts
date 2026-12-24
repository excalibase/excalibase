export type LogSourceKind = 'database' | 'function' | 'app';

export interface LogLine {
  readonly key: string;
  readonly sourceId: string;
  readonly sourceName: string;
  readonly timeMs: number | null;
  readonly level?: string;
  readonly pod?: string;
  readonly text: string;
}

// What a source hands over before it has a key.
export interface RawLine {
  readonly timeMs: number | null;
  readonly level?: string;
  readonly pod?: string;
  readonly text: string;
}

export const MAX_KEPT_LINES = 3000;

const DATE_TIME = /^(\d{4}-\d{2}-\d{2})[ T](\d{2}:\d{2}:\d{2}(?:\.\d+)?)/;
const ZONE = /^ ?(Z|UTC|[+-]\d{2}(?::?\d{2})?)/;
const JSON_TIME_KEYS = ['ts', 'time', 'timestamp'] as const;
const MAX_JSON_LINE = 4000;
// Epoch seconds below this, epoch milliseconds above.
const SECONDS_LIMIT = 1e11;

// A real log time is a finite instant after 1970; anything else is "no time".
export function validTime(timeMs: number | null | undefined): number | null {
  return typeof timeMs === 'number' && Number.isFinite(timeMs) && timeMs > 0 ? timeMs : null;
}

// Only a time the line states with a zone counts; a guessed zone would put the line at the wrong hour.
// Browsers read fractions longer than milliseconds differently, so cut them first.
function toMilliseconds(value: string): string {
  return value.replace(/(\.\d{3})\d+/, '$1');
}

function parseZoned(value: string): number | null {
  const text = value.trim();
  const stamp = DATE_TIME.exec(text);
  const found = stamp ? ZONE.exec(text.slice(stamp[0].length)) : null;
  if (!stamp || !found) return null;
  let zone = found[1] === 'UTC' ? 'Z' : found[1];
  if (/^[+-]\d{2}$/.test(zone)) zone += ':00';
  if (/^[+-]\d{4}$/.test(zone)) zone = `${zone.slice(0, 3)}:${zone.slice(3)}`;
  return validTime(Date.parse(`${stamp[1]}T${toMilliseconds(stamp[2])}${zone}`));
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
  return typeof value === 'string' && /(?:Z|[+-]\d{2}:?\d{2})$/i.test(value) ? validTime(Date.parse(toMilliseconds(value))) : null;
}

// The same time and text twice in one answer are two lines; the same pair in a later answer is the same line again.
export function keyLines(sourceId: string, lines: readonly RawLine[]): { key: string; line: RawLine }[] {
  const seen = new Map<string, number>();
  return lines.map((line) => {
    const base = `${sourceId}|${line.pod ?? ''}|${line.timeMs ?? ''}|${line.text}`;
    const count = seen.get(base) ?? 0;
    seen.set(base, count + 1);
    return { key: `${base}|${count}`, line };
  });
}

// A new store with the incoming lines added; a line already held has the same key, so it is not doubled.
// Timed and untimed lines are capped apart so one kind never pushes out the other; the newest of each are kept
// and the keys of the lines let go are returned, so the page can say how many.
export function addLines(
  held: ReadonlyMap<string, LogLine>,
  sourceId: string,
  sourceName: string,
  incoming: readonly RawLine[],
  cap: number = MAX_KEPT_LINES,
): { held: Map<string, LogLine>; dropped: string[] } {
  const next = new Map(held);
  for (const { key, line } of keyLines(sourceId, incoming)) {
    next.set(key, { key, sourceId, sourceName, timeMs: validTime(line.timeMs), level: line.level, pod: line.pod, text: line.text });
  }
  const { timed, untimed } = orderLines(next);
  const dropped = [...timed.slice(0, Math.max(0, timed.length - cap)), ...untimed.slice(0, Math.max(0, untimed.length - cap))].map((line) => line.key);
  for (const key of dropped) next.delete(key);
  return { held: next, dropped };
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

// The database log is plain text. A live-tail poll answers only what is new since the last line, to be added to
// what is shown (EXC-1266).
interface StampedLine {
  readonly text: string;
  readonly timeMs: number | null;
}

// A line with no time of its own goes with the line before it in the same answer, or the first timed one after.
function stamped(logs: string): StampedLine[] {
  const texts = logs.split('\n').filter((text) => text.trim() !== '');
  const own = texts.map(databaseLineTime);
  let last: number | null = own.find((time) => time !== null) ?? null;
  return texts.map((text, i) => {
    last = own[i] ?? last;
    return { text, timeMs: last };
  });
}

// How far ahead of this browser's clock a line's time may be and still say where a poll asks from.
const CLOCK_SKEW_MS = 60_000;

// A continuation line may start with any date the database was given: one still to come is not the log's.
export function newestLogTime(logs: string): number | null {
  const latest = Date.now() + CLOCK_SKEW_MS;
  const times = stamped(logs).flatMap((line) => (line.timeMs === null || line.timeMs > latest ? [] : [line.timeMs]));
  return times.length > 0 ? Math.max(...times) : null;
}

// The stored log answers newest first, the live one oldest first; null when the lines do not say.
function newestFirst(lines: readonly StampedLine[]): boolean | null {
  const first = lines[0]?.timeMs ?? null;
  const last = lines.at(-1)?.timeMs ?? null;
  return first === null || last === null || first === last ? null : first > last;
}

export function mergeLogText(held: string, incoming: string, cap: number, sinceMs: number): string {
  const before = stamped(held);
  const after = stamped(incoming);
  // With its time: a statement run again writes the same continuation lines.
  const key = (line: StampedLine) => `${line.timeMs ?? ''}|${line.text}`;
  const known = new Set(before.map(key));
  const fresh = after.filter((line) => !known.has(key(line)));
  const descending = newestFirst(before) ?? newestFirst(after) ?? true;
  const all = descending ? [...fresh, ...before] : [...before, ...fresh];
  const sorted = all
    .filter((line) => line.timeMs === null || line.timeMs >= sinceMs)
    .sort((a, b) => (descending ? -1 : 1) * ((a.timeMs ?? 0) - (b.timeMs ?? 0)));
  const kept = descending ? sorted.slice(0, cap) : sorted.slice(-cap);
  return kept.map((line) => `${line.text}\n`).join('');
}
