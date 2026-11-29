import { useState } from 'react';
import { X } from 'lucide-react';
import { useOrgCredits } from '../../../api/credits';
import { useBillingStart, useFeatureEnabled } from '../../../hooks/useDeploymentMode';
import { useCurrentOrg } from '../../../hooks/useMemberOrgs';
import { useAuthStore } from '../../../stores/auth-store';
import { dollars } from '../../../pages/usage/creditsFormat';
import { parseInstant } from '../../../utils/instant';

// One dismissal per person, org and date: someone else on the same browser, or another org, still hears of it.
const storageKey = (userId: string | undefined, orgId: string, startsAt: string) => `studio.billingStartDismissed:${userId ?? ''}:${orgId}:${startsAt}`;

// The mail names the date the same way: day, month and year in UTC, since billing runs in UTC.
const utcDate = (instant: number) => new Date(instant).toLocaleDateString('en-GB', { day: 'numeric', month: 'short', year: 'numeric', timeZone: 'UTC' });

function wasDismissed(key: string): boolean {
  try {
    return localStorage.getItem(key) === '1';
  } catch {
    return false;
  }
}

function remember(key: string) {
  try {
    localStorage.setItem(key, '1');
  } catch {
    // The dismissal lasts until the page closes.
  }
}

// The notice that usage billing starts on a date (CREDITS_BILLING_STARTS_AT), for org members while the
// date is ahead. It is dismissed per date: a later date is news again.
export function BillingStartBanner() {
  const { org } = useCurrentOrg();
  const creditsOn = useFeatureEnabled('credits').enabled;
  const { startsAt, termsUrl } = useBillingStart();
  const userId = useAuthStore((state) => state.user?.id);
  const { data } = useOrgCredits(org?.id, creditsOn);
  const [dismissedNow, setDismissedNow] = useState<string | null>(null);
  const starts = startsAt ? parseInstant(startsAt) : Number.NaN;
  if (!org || !creditsOn || !startsAt || Number.isNaN(starts) || starts <= Date.now()) return null;
  const key = storageKey(userId, org.id, startsAt);
  if (dismissedNow === key || wasDismissed(key)) return null;
  const credit = data ? `your ${dollars(data.balanceMicros)} credit` : 'your credit';
  return (
    <output data-testid="billing-start-banner" className="flex w-full flex-wrap items-center gap-x-3 gap-y-1 border-b border-blue-500/30 bg-blue-500/10 px-4 py-2 text-sm text-blue-300">
      <span className="min-w-0 flex-1">
        Usage billing starts on {utcDate(starts)} (UTC). Nothing is charged before then. From then, what you run is drawn from {credit} until it is used up or expires.{' '}
        {termsUrl && (
          <a href={termsUrl} target="_blank" rel="noopener noreferrer" className="font-medium underline">Credit terms</a>
        )}
      </span>
      <button
        type="button"
        aria-label="Dismiss the billing start notice"
        className="rounded p-1 hover:bg-blue-500/20"
        onClick={() => {
          remember(key);
          setDismissedNow(key);
        }}
      >
        <X className="h-4 w-4" aria-hidden="true" />
      </button>
    </output>
  );
}
