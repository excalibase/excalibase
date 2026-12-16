import { useState } from 'react';
import { AlertTriangle } from 'lucide-react';
import { UNDO_REVIEW_PAGE_SIZE, useUndoReview, type AccessChangeKind, type UndoReview as Review } from '../../api/account';
import { Button } from '../../components/Button';
import { formatInstant } from '../../utils/instant';
import { Section } from '../usage/UsageParts';

const SECTION_TITLE = 'Changes to review';

const KIND_LABELS: Record<AccessChangeKind, string> = {
  member_kept: 'Member added, kept as the only owner',
  org_access: 'Role or access changed',
  project_member: 'Added to a project',
  project_role: 'Project role changed',
  policy_edit: 'Policy edited',
  service_account_enabled: 'Service account turned on',
  service_account_disabled: 'Service account turned off',
};

const plural = (count: number) => (count === 1 ? '1 change' : `${count} changes`);

// After an undo of a change of address: what the account changed in that window and the undo left in
// place, so the owner can check each and change it back by hand where it was not theirs.
export function UndoReview() {
  const [offset, setOffset] = useState(0);
  const { data: review, isError, refetch, isFetching } = useUndoReview(offset);
  if (isError) {
    return (
      <Section title={SECTION_TITLE}>
        <div role="alert" className="flex items-center gap-3 text-bad-text">
          <span>Could not load the changes to review.</span>
          <Button type="button" variant="secondary" disabled={isFetching} onClick={() => void refetch()}>
            Try again
          </Button>
        </div>
      </Section>
    );
  }
  if (!review || review.total === 0) return null;
  return (
    <Section title={SECTION_TITLE}>
      <div className="space-y-3" data-testid="undo-review">
        <p className="flex items-start gap-2 text-text-secondary">
          <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0 text-warn-text" aria-hidden="true" />
          <span>
            A change of your address was undone on {formatInstant(review.revertedAt)}. The undo signed everyone out and removed members your
            account added, but these changes made from your account since {formatInstant(review.since)} are still in place. Check each one and
            change back any you did not make.
          </span>
        </p>
        <ChangesTable review={review} />
        <Pager review={review} busy={isFetching} onPage={setOffset} />
      </div>
    </Section>
  );
}

function ChangesTable({ review }: Readonly<{ review: Review }>) {
  return (
    <div className="overflow-x-auto">
      <table className="w-full text-sm">
        <thead>
          <tr className="text-left text-text-tertiary">
            <th className="py-1 pr-3 font-normal">When</th>
            <th className="py-1 pr-3 font-normal">Organization</th>
            <th className="py-1 pr-3 font-normal">Change</th>
            <th className="py-1 font-normal">Who or what</th>
          </tr>
        </thead>
        <tbody>
          {review.changes.map((change, index) => (
            <tr key={`${review.offset + index}-${change.at}-${change.kind}`} className="border-t border-border-primary text-text-primary">
              <td className="py-1 pr-3 whitespace-nowrap">{formatInstant(change.at)}</td>
              <td className="py-1 pr-3">{change.orgName || change.orgId}</td>
              <td className="py-1 pr-3">{KIND_LABELS[change.kind] ?? change.kind}</td>
              <td className="py-1 break-all">{change.subject}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

// The total always shows; paging only when the list is longer than a page.
function Pager({ review, busy, onPage }: Readonly<{ review: Review; busy: boolean; onPage: (offset: number) => void }>) {
  if (review.total <= UNDO_REVIEW_PAGE_SIZE) {
    return <p className="text-sm text-text-tertiary">{plural(review.total)}</p>;
  }
  const last = Math.min(review.offset + review.changes.length, review.total);
  return (
    <div className="flex items-center justify-between gap-3 text-sm text-text-tertiary">
      <span>
        Showing {review.offset + 1}–{last} of {plural(review.total)}
      </span>
      <div className="flex gap-2">
        <Button type="button" variant="secondary" disabled={busy || review.offset === 0} onClick={() => onPage(Math.max(0, review.offset - UNDO_REVIEW_PAGE_SIZE))}>
          Previous
        </Button>
        <Button type="button" variant="secondary" disabled={busy || last >= review.total} onClick={() => onPage(review.offset + UNDO_REVIEW_PAGE_SIZE)}>
          Next
        </Button>
      </div>
    </div>
  );
}
