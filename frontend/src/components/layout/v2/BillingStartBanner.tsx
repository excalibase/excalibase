import { useState } from 'react';
import { X } from 'lucide-react';
import { useOrgCredits } from '../../../api/credits';
import { useBillingStart, useFeatureEnabled } from '../../../hooks/useDeploymentMode';
import { useCurrentOrg } from '../../../hooks/useMemberOrgs';
import { dollars } from '../../../pages/usage/creditsFormat';
import { parseInstant } from '../../../utils/instant';

const STORAGE_PREFIX = 'studio.billingStartDismissed:';

function wasDismissed(startsAt: string): boolean {
  try {
    return localStorage.getItem(STORAGE_PREFIX + startsAt) === '1';
  } catch {
    return false;
  }
}

function remember(startsAt: string) {
  try {
    localStorage.setItem(STORAGE_PREFIX + startsAt, '1');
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
  const { data } = useOrgCredits(org?.id, creditsOn);
  const [dismissedNow, setDismissedNow] = useState<string | null>(null);
  const starts = startsAt ? parseInstant(startsAt) : Number.NaN;
  if (!org || !creditsOn || !startsAt || Number.isNaN(starts) || starts <= Date.now()) return null;
  if (dismissedNow === startsAt || wasDismissed(startsAt)) return null;
  const credit = data ? `Your ${dollars(data.balanceMicros)} credit` : 'Your credit';
  return (
    <output data-testid="billing-start-banner" className="flex w-full flex-wrap items-center gap-x-3 gap-y-1 border-b border-blue-500/30 bg-blue-500/10 px-4 py-2 text-sm text-blue-300">
      <span className="min-w-0 flex-1">
        Usage billing starts on {new Date(starts).toLocaleDateString()}. {credit} covers what you run from then, until it is used up.{' '}
        {termsUrl && (
          <a href={termsUrl} target="_blank" rel="noopener noreferrer" className="font-medium underline">Credit terms</a>
        )}
      </span>
      <button
        type="button"
        aria-label="Dismiss"
        className="rounded p-1 hover:bg-blue-500/20"
        onClick={() => {
          remember(startsAt);
          setDismissedNow(startsAt);
        }}
      >
        <X className="h-4 w-4" aria-hidden="true" />
      </button>
    </output>
  );
}
