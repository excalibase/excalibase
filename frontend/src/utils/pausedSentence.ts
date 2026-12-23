import type { DatabaseInstance } from '../types';

// What a paused project says of itself. A deletion that was asked for and not yet scheduled is finished by the platform.
export function pausedSentence({ pauseReason, deletionScheduledAt }: Pick<DatabaseInstance, 'pauseReason' | 'deletionScheduledAt'>): string {
  if (pauseReason === 'deletion' && deletionScheduledAt) {
    return "This project's deletion is not finished yet; it goes on by itself. Resume the project to keep it.";
  }
  return `This project is paused ${pauseReason ? `(${pauseReason})` : ''}. Click Resume to bring it back online.`;
}
