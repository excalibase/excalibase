import { AlertTriangle } from 'lucide-react';
import { useUndoReview, type AccessChangeKind } from '../../api/account';
import { formatInstant } from '../../utils/instant';
import { Section } from '../usage/UsageParts';

const KIND_LABELS: Record<AccessChangeKind, string> = {
  member_kept: 'Member added, kept as the only owner',
  org_access: 'Role or access changed',
  project_member: 'Added to a project',
  project_role: 'Project role changed',
  policy_edit: 'Policy edited',
  service_account_enabled: 'Service account turned on',
  service_account_disabled: 'Service account turned off',
};

// After an undo of a change of address: what the account changed in that window and the undo left in
// place, so the owner can check each and change it back by hand where it was not theirs.
export function UndoReview() {
  const { data: review } = useUndoReview();
  if (!review || review.changes.length === 0) return null;
  return (
    <Section title="Changes to review">
      <div className="space-y-3" data-testid="undo-review">
        <p className="flex items-start gap-2 text-text-secondary">
          <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0 text-amber-400" aria-hidden="true" />
          <span>
            A change of your address was undone on {formatInstant(review.revertedAt)}. The undo signed everyone out and removed members your
            account added, but these changes made from your account since {formatInstant(review.since)} are still in place. Check each one and
            change back any you did not make.
          </span>
        </p>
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
              {review.changes.map((change) => (
                <tr key={`${change.at}-${change.kind}-${change.orgId}-${change.subject}`} className="border-t border-border-primary text-text-primary">
                  <td className="py-1 pr-3 whitespace-nowrap">{formatInstant(change.at)}</td>
                  <td className="py-1 pr-3">{change.orgName || change.orgId}</td>
                  <td className="py-1 pr-3">{KIND_LABELS[change.kind] ?? change.kind}</td>
                  <td className="py-1 break-all">{change.subject}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </div>
    </Section>
  );
}
