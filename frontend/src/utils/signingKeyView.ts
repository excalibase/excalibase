import { parseInstant } from './instant';

// A staged key is published this long before it may sign; the server refuses sooner, this only says when.
export const PUBLISH_WINDOW_MS = 30 * 60_000;
export const EMERGENCY_WORD = 'expire-access-tokens';

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;
// Go writes a time that was never set as year 1.
const UNSET_BEFORE = Date.parse('1971-01-01T00:00:00Z');

function plural(count: number, unit: string): string {
  return `${count} ${unit}${count === 1 ? '' : 's'}`;
}

// How old a key is, in the largest whole unit; "unknown" for a time that cannot be read.
export function keyAge(at: string | undefined, now: number = Date.now()): string {
  const started = parseInstant(at);
  if (Number.isNaN(started)) return 'unknown';
  const age = Math.max(0, now - started);
  if (age < MINUTE) return 'less than a minute';
  if (age < HOUR) return plural(Math.floor(age / MINUTE), 'minute');
  if (age < DAY) return plural(Math.floor(age / HOUR), 'hour');
  return plural(Math.floor(age / DAY), 'day');
}

// When a staged key has been published long enough to sign; NaN when its time cannot be read.
export function promoteOpensAt(stagedAt: string | undefined): number {
  return parseInstant(stagedAt) + PUBLISH_WINDOW_MS;
}

// Until when the previous key is still accepted, or null when no time is recorded.
export function retireAfterOf(status: { retire_after?: string }): number | null {
  const at = parseInstant(status.retire_after);
  return Number.isNaN(at) || at < UNSET_BEFORE ? null : at;
}

// The word typed before a rotation step goes: its name, or the server's own word for an emergency.
export function confirmWord(op: 'stage' | 'promote' | 'retire' | 'emergency'): string {
  return op === 'emergency' ? EMERGENCY_WORD : op;
}
