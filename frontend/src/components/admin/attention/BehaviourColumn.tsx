import { useState } from 'react';
import { useBehaviourReviews, useDismissBehaviour } from '../../../hooks/useAdminConsole';
import type { BehaviourDetection, BehaviourReview, DetectionState } from '../../../api/adminConsole';
import { serverErrorMessage } from '../../../utils/serverError';
import { formatInstant } from '../../../utils/instant';
import { relativeTime } from '../../../utils/relativeTime';
import { Button } from '../../Button';
import { ReasonDialog } from '../ReasonDialog';
import { InfiniteColumn } from './InfiniteColumn';
import { countOf } from '../../../utils/plural';

// One app (or one owner as a whole) with every signal raised on it.
interface Group {
  readonly key: string;
  readonly reviews: BehaviourReview[];
}

const humanSignal = (signal: string) => signal.replaceAll('_', ' ');

function groupByApp(reviews: BehaviourReview[]): Group[] {
  const groups = new Map<string, BehaviourReview[]>();
  for (const review of reviews) {
    const key = `${review.ownerId}/${review.projectId}/${review.appId}`;
    groups.set(key, [...(groups.get(key) ?? []), review]);
  }
  return [...groups].map(([key, items]) => ({ key, reviews: items }));
}

const earliest = (reviews: BehaviourReview[]) => reviews.map((review) => review.firstSeen).sort((a, b) => a.localeCompare(b))[0];

function GroupRow({ group, onDismiss }: { readonly group: Group; readonly onDismiss: (group: Group) => void }) {
  const first = group.reviews[0];
  const since = earliest(group.reviews);
  const signals = [...new Set(group.reviews.map((review) => humanSignal(review.signal)))].sort((a, b) => a.localeCompare(b)).join(', ');
  const where = first.appId ? `${first.projectName || first.projectId} / ${first.appName || first.appId}` : `All of ${first.ownerEmail || first.ownerId}’s apps`;
  return (
    <li className="rounded px-1 py-1 text-sm space-y-0.5">
      <div className="flex items-baseline justify-between gap-2">
        <span className="truncate font-medium" title={where}>{where}</span>
        <time className="shrink-0 text-xs text-text-tertiary" dateTime={since} title={formatInstant(since)}>{relativeTime(since)}</time>
      </div>
      <div className="flex items-baseline justify-between gap-2 text-xs text-text-tertiary">
        <span className="truncate" title={first.ownerEmail}>{first.ownerEmail || first.ownerId}</span>
        <span className="shrink-0 rounded bg-surface-hover px-1.5 py-0.5 text-text-secondary">{first.level}</span>
      </div>
      <div className="flex items-center justify-between gap-2">
        <span className="truncate text-xs text-text-secondary" title={signals}>{signals}</span>
        <Button size="sm" variant="ghost" onClick={() => onDismiss(group)}>Dismiss</Button>
      </div>
    </li>
  );
}

// Whether detection can see. Anything but ok and partial means an empty list proves nothing, so it never reads as clean.
function DetectionNotice({ detection }: { readonly detection: BehaviourDetection }) {
  const names = detection.unmeasuredApps.map((app) => app.appName || app.appId).join(', ');
  switch (detection.state) {
    case 'blind':
      return <li role="alert" className="text-xs text-bad-text">Detection is blind since {detection.since ? formatInstant(detection.since) : 'an unknown time'}{detection.stage ? ` (${detection.stage})` : ''}. Nothing is being checked.</li>;
    case 'unknown':
      return <li role="alert" className="text-xs text-bad-text">Detection status could not be read. Treat the list as incomplete.</li>;
    case 'starting':
      return <li className="text-xs text-warn-text">Detection has not run yet.</li>;
    case 'off':
      return <li className="text-xs text-text-tertiary">Behaviour detection is off on this install.</li>;
    case 'partial':
      return <li className="text-xs text-warn-text">{countOf(detection.unmeasured, 'running app')} {detection.unmeasured === 1 ? 'is' : 'are'} not measured{names ? `: ${names}` : ''}. {detection.unmeasured === 1 ? 'It is' : 'They are'} not counted as clean.</li>;
    default:
      return null;
  }
}

// Only a detector that ran may say nothing is flagged, and with unmeasured apps it says only so of the measured ones.
function emptyText(state: DetectionState | undefined) {
  if (state === 'ok') return 'Nothing flagged.';
  return state === 'partial' ? 'Nothing flagged among the measured apps.' : '';
}

const muteWords = (days: number | undefined) => {
  if (days === undefined) return 'a while';
  return days === 1 ? '1 day' : `${days} days`;
};

// The detector looks and records; this column is where a person decides. It acts on nothing.
export function BehaviourColumn() {
  const query = useBehaviourReviews();
  const dismiss = useDismissBehaviour();
  const [pending, setPending] = useState<Group | null>(null);
  const groups = groupByApp(query.data?.items ?? []);
  const detection = query.data?.detection;
  const confirm = (reason: string) => {
    if (!pending) return;
    dismiss.mutate({ ids: pending.reviews.map((review) => review.id), reason }, { onSuccess: () => setPending(null) });
  };
  return (
    <>
      <InfiniteColumn
        title="Behaviour" total={query.data ? groups.length : undefined} count={groups.length}
        isLoading={query.isLoading} loadError={query.isError ? serverErrorMessage(query.error, 'Could not be read') : undefined}
        hasMore={false} isLoadingMore={false} onLoadMore={() => {}} onRetry={() => { void query.refetch(); }}
        emptyText={emptyText(detection?.state)}
      >
        {detection && <DetectionNotice detection={detection} />}
        {groups.map((group) => <GroupRow key={group.key} group={group} onDismiss={(picked) => { dismiss.reset(); setPending(picked); }} />)}
      </InfiniteColumn>
      {pending && (
        <ReasonDialog
          title="Dismiss behaviour review"
          description={`The finding is muted for ${muteWords(query.data?.muteDays)} unless it grows. Nothing is stopped or changed.`}
          confirmLabel="Dismiss"
          busy={dismiss.isPending}
          error={dismiss.error ? serverErrorMessage(dismiss.error, 'The review could not be dismissed') : undefined}
          onConfirm={confirm}
          onCancel={() => setPending(null)}
        />
      )}
    </>
  );
}
