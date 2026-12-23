import { cn } from '../../../utils/cn';
import { useAbuseAnalytics, useStorageAnalytics } from '../../../hooks/useAdminAnalytics';
import { ANALYTICS_TABS } from './analyticsTabs';

interface Chip {
  id: string;
  tone: 'bad' | 'warn';
  text: string;
  tab: string;
}

const refusedText = (count: number) =>
  count === 1 ? '1 account had a deploy refused and is still active' : `${count} accounts had a deploy refused and are still active`;

// The few things worth a look first, each a jump to the tab that explains it.
export function AttentionChips({ onGo }: { readonly onGo: (tab: string) => void }) {
  const abuse = useAbuseAnalytics(true);
  const storage = useStorageAnalytics(true);
  const chips: Chip[] = [];
  const stillActive = abuse.data?.refusedStillActive ?? 0;
  if (stillActive > 0) chips.push({ id: 'abuse', tone: 'bad', text: refusedText(stillActive), tab: ANALYTICS_TABS.abuse });
  // Only once the answer is in and no database was sampled: an unknown is not an alarm.
  if (storage.data?.projectsMeasured === 0) chips.push({ id: 'storage', tone: 'warn', text: 'Storage numbers are not collected yet', tab: ANALYTICS_TABS.storage });
  return (
    <div aria-label="Needs attention" className="flex flex-wrap gap-2">
      {chips.map((chip) => (
        <button
          key={chip.id} type="button" onClick={() => onGo(chip.tab)}
          className="flex items-center gap-2 rounded-md border border-border-primary bg-surface-card px-3 py-1.5 text-sm text-text-primary hover:border-text-tertiary"
        >
          <i className={cn('w-2 h-2 rounded-full', chip.tone === 'bad' ? 'bg-color-error' : 'bg-color-warning')} />
          {chip.text}
        </button>
      ))}
    </div>
  );
}
