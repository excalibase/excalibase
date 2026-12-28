import type { CreditOverview, CreditZero } from '../../../api/credits';
import { daysLeft, dollars } from '../../../pages/usage/creditsFormat';
import { parseInstant } from '../../../utils/instant';
import { addCreditText } from '../../../utils/support';

export interface CreditNotice {
  tone: 'bad' | 'warn';
  text: string;
}

// Credit expiring this soon is worth a banner of its own.
const EXPIRY_WARNING_DAYS = 7;

const plural = (count: number) => `${count} day${count === 1 ? '' : 's'}`;
const dateOf = (instant: string) => new Date(parseInstant(instant)).toLocaleDateString();

// What credit at zero refuses at once; the mail says the same.
export const BLOCKED_AT_ZERO = 'Until credit returns, adding disk, or compute above your free allowance, is refused.';

// The day and the time of the pause, in the viewer's zone.
export function dayAndTime(instant: string): string {
  const at = new Date(parseInstant(instant));
  return `${at.toLocaleDateString()} at ${at.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}`;
}

// What happens to what already runs. It names a pause only when the server says there is something to
// pause: with that unknown it says nothing about it.
export function pauseSentence(zero: CreditZero, now: Date): string {
  const ends = zero.graceEndsAt ? parseInstant(zero.graceEndsAt) : Number.NaN;
  const inGrace = Number.isNaN(ends) || ends > now.getTime();
  if (zero.willPause === false) return `${inGrace ? 'Nothing you run will be paused' : 'Nothing is paused'}: what you run fits your free allowance.`;
  if (zero.willPause !== true) return '';
  if (!inGrace) return 'Compute above your free allowance is about to be paused. Your data is kept.';
  const when = zero.graceEndsAt ? ` on ${dayAndTime(zero.graceEndsAt)} (in ${plural(daysLeft(zero.graceEndsAt, now) ?? 0)})` : ' soon';
  return `Compute above your free allowance pauses${when}.`;
}

function usedUp(zero: CreditZero, now: Date, supportEmail: string | undefined): CreditNotice {
  const start = 'Your credit is used up.';
  if (zero.paused.length > 0) {
    return { tone: 'bad', text: `${start} Compute above your free allowance is paused and your data is kept. ${addCreditText(supportEmail)} Paused services then start again by themselves.` };
  }
  const parts = [start, BLOCKED_AT_ZERO, pauseSentence(zero, now), addCreditText(supportEmail)];
  return { tone: 'bad', text: parts.filter(Boolean).join(' ') };
}

// The one thing the global banner says about an org's credit, or nothing: used up,
// then expiring within a week, then running low. A read that did not carry the
// section is treated as nothing to say, never as an error.
export function creditNotice(overview: CreditOverview | undefined, now: Date, supportEmail?: string): CreditNotice | undefined {
  const zero = overview?.zero;
  if (!overview?.metering || !zero || typeof zero !== 'object') return undefined;
  if (zero.atZero) return usedUp(zero, now, supportEmail);
  const left = daysLeft(overview.nextExpiry, now);
  if (overview.nextExpiry && left !== null && left <= EXPIRY_WARNING_DAYS) {
    return { tone: 'warn', text: `Your credit expires on ${dateOf(overview.nextExpiry)} (in ${plural(left)}). After that, adding disk, or compute above your free allowance, is refused, and compute above it pauses after a grace period.` };
  }
  if (zero.lowCredit) return { tone: 'warn', text: `Your credit is running low: ${dollars(overview.balanceMicros)} left.` };
  return undefined;
}
