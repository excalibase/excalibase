import type { DatabaseInstance } from '../types';

// The server's words for a deletion it finishes by itself.
export const DELETION_CONTINUES = 'The deletion has started and goes on by itself. When the project is stopped, it is scheduled for deletion, and you can cancel for 7 days.';

// A deletion that was asked for, whose stop is recorded and that is not yet scheduled.
export function deletionUnfinished({ status, pauseReason, deletionScheduledAt }: Pick<DatabaseInstance, 'status' | 'pauseReason' | 'deletionScheduledAt'>): boolean {
  return pauseReason === 'deletion' && Boolean(deletionScheduledAt) && (status === 'PAUSING' || status === 'PAUSED');
}

// What a paused project says of itself. A deletion that was asked for and not yet scheduled is finished by the platform.
export function pausedSentence({ pauseReason, deletionScheduledAt }: Pick<DatabaseInstance, 'pauseReason' | 'deletionScheduledAt'>): string {
  if (pauseReason === 'deletion' && deletionScheduledAt) {
    return "This project's deletion is not finished yet; it goes on by itself. Resume the project to keep it.";
  }
  return `This project is paused ${pauseReason ? `(${pauseReason})` : ''}. Click Resume to bring it back online.`;
}
