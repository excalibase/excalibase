import type { DatabaseInstance } from '../types';

// The server's words for a deletion it finishes by itself.
export const DELETION_CONTINUES = 'The deletion has started and goes on by itself. When the project is stopped, it is scheduled for deletion, and you can cancel for 7 days.';

// A deletion that was asked for, whose stop is recorded and that is not yet scheduled.
export function deletionUnfinished({ status, pauseReason, deletionScheduledAt }: Pick<DatabaseInstance, 'status' | 'pauseReason' | 'deletionScheduledAt'>): boolean {
  return pauseReason === 'deletion' && Boolean(deletionScheduledAt) && (status === 'PAUSING' || status === 'PAUSED');
}

// The reasons a customer is told, in plain words. Any other word is the platform's own and is left out.
const PAUSE_REASON: Record<string, string> = { idle: 'idle', idle_7d: 'idle', manual: 'manual', tier_limit: 'plan limit', credits: 'credit used up' };

export function pauseReasonWords(reason: string | undefined): string | undefined {
  return reason && Object.hasOwn(PAUSE_REASON, reason) ? PAUSE_REASON[reason] : undefined;
}

// A project stopped part way that the server says a resume would act on: what it says of itself.
export function stoppedPartWay({ status, canResume, failureMessage }: Pick<DatabaseInstance, 'status' | 'canResume' | 'failureMessage'>): string | undefined {
  if (status !== 'PAUSING' || !canResume) return undefined;
  return failureMessage ?? 'This project did not finish pausing. Resume the project to bring it back online.';
}

// What a paused database says of itself. A deletion that was asked for and not yet scheduled is finished by the platform.
export function pausedSentence({ pauseReason, deletionScheduledAt }: Pick<DatabaseInstance, 'pauseReason' | 'deletionScheduledAt'>): string {
  if (pauseReason === 'deletion' && deletionScheduledAt) {
    return "This project's deletion is not finished yet; it goes on by itself. Resume the project to keep it.";
  }
  const words = pauseReasonWords(pauseReason);
  const because = words ? ` (${words})` : '';
  return `This database is paused${because}. Click Resume to bring it back online.`;
}

// What a paused database's project still uses: the list of the pause card, and the one sentence of the projects page.
export const STILL_COUNTS = ["The database's disk", 'Running apps, until you pause each one', 'The functions runtime, if the project has one'];
const asPart = (item: string) => item.charAt(0).toLowerCase() + item.slice(1);
export const STILL_COUNTS_SENTENCE = `Still counted in your usage: ${STILL_COUNTS.map(asPart).join('; ')}.`;
