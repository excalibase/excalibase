import { Badge, type BadgeTone } from '../../../ui/v2/Badge';
import { parseInstant } from '../../../../utils/instant';

const STATES: Record<string, readonly [string, BadgeTone]> = {
  WAITING: ['Waiting', 'neutral'], DORMANT: ['Waiting', 'neutral'], QUEUED: ['Queued', 'neutral'],
  RUNNING: ['Running', 'warn'], PAUSED: ['Paused', 'warn'], KILLING: ['Stopping', 'warn'],
  SUCCESS: ['Succeeded', 'ok'], WARNING: ['Succeeded with warnings', 'warn'], FAILED: ['Failed', 'bad'],
  TIMED_OUT: ['Timed out', 'bad'], KILLED: ['Stopped', 'neutral'], LOST: ['Lost', 'bad'], SKIPPED: ['Skipped', 'neutral'],
};

export function StateBadge({ state }: { readonly state: string }) {
  const [label, tone] = STATES[state] ?? [state, 'neutral' as BadgeTone];
  return <Badge tone={tone}>{label}</Badge>;
}

export const stateLabel = (state: string): string => STATES[state]?.[0] ?? state;

// How long something took; a dash while it has not both started and ended.
export function duration(from: string | undefined, to: string | undefined): string {
  if (!from || !to) return '—';
  const ms = parseInstant(to) - parseInstant(from);
  if (Number.isNaN(ms) || ms < 0) return '—';
  if (ms < 1000) return `${ms} ms`;
  const seconds = Math.round(ms / 1000);
  return seconds < 60 ? `${seconds} s` : `${Math.floor(seconds / 60)} min ${seconds % 60} s`;
}
