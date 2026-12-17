import type { BulkProgress } from '../../../../api/creditBulk';
import { KpiRow } from '../../analytics/AnalyticsKit';

interface BulkProgressViewProps {
  readonly progress: BulkProgress;
  readonly running: boolean;
  readonly onContinue: () => void;
}

// What a run did. A run that stopped early says so and offers to carry on; running a campaign again never grants twice.
export function BulkProgressView({ progress, running, onContinue }: BulkProgressViewProps) {
  return (
    <section aria-label="Result" className="space-y-3">
      <h3 className="text-sm font-semibold">Result for <span className="font-mono">{progress.campaign}</span></h3>
      <KpiRow items={[
        { label: 'Granted', value: progress.granted, note: `${progress.applied} applied now, ${progress.pending} waiting for terms` },
        { label: 'Already granted', value: progress.skippedAlready, note: 'skipped, once per campaign' },
        { label: 'No longer eligible', value: progress.skippedIneligible, note: 'suspended, inactive or unverified since the preview' },
        { label: 'Failed', value: progress.failed, note: progress.failed > 0 ? 'run again to retry these' : 'none', tone: progress.failed > 0 ? 'bad' : 'neutral' },
      ]}
      />
      {progress.done
        ? <output className="block text-sm text-ok-text">Done: every matching organization has been reached.</output>
        : (
          <output className="block text-sm text-warn-text">
            Stopped before the end of the list. Run it again with a fresh two-step code to carry on; nobody is granted twice.{' '}
            <button type="button" className="underline" disabled={running} onClick={onContinue}>Run again</button>
          </output>
        )}
    </section>
  );
}
