import type { BulkFilter } from '../../../../api/creditBulk';
import { microsFromDollars } from '../../../../pages/usage/creditsFormat';

const MICROS_PER_CENT = 10_000;
const CAMPAIGN_KEY = /^[A-Za-z0-9][A-Za-z0-9._:-]{2,63}$/;
export const MIN_REASON = 8;

export interface BulkFormValues {
  readonly createdBefore: string; // a date, UTC
  readonly excludeGranted: boolean;
  readonly campaign: string;
  readonly amount: string; // dollars
  readonly reason: string;
}

export const emptyBulkForm: BulkFormValues = { createdBefore: '', excludeGranted: false, campaign: '', amount: '', reason: '' };

// Whole cents from "100" or "12.50"; null for anything else, including a fraction of a cent.
export function centsFromDollars(text: string): number | null {
  const micros = microsFromDollars(text);
  return micros !== null && micros % MICROS_PER_CENT === 0 ? micros / MICROS_PER_CENT : null;
}

export const filterOf = (form: BulkFormValues): BulkFilter | null =>
  form.createdBefore ? { createdBefore: `${form.createdBefore}T00:00:00Z`, excludeGranted: form.excludeGranted } : null;

export const campaignKeyValid = (key: string) => CAMPAIGN_KEY.test(key);

// What is wrong with the grant's own fields, in the order a person fills them; null when it can go to the dialog.
export function grantProblem(form: BulkFormValues): string | null {
  if (!form.campaign) return 'Give the campaign a key.';
  if (!campaignKeyValid(form.campaign)) return 'The campaign key is 3 to 64 letters, digits, dots, dashes, underscores or colons.';
  if (centsFromDollars(form.amount) === null) return 'Enter an amount in dollars and cents, like 100 or 12.50.';
  if (form.reason.trim().length < MIN_REASON) return `Write a reason of at least ${MIN_REASON} characters.`;
  return null;
}
