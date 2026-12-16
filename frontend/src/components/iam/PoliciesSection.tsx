import { useState } from 'react';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { serverErrorMessage } from '../../utils/serverError';
import { deletePolicy, type Policy } from '../../api/iam';
import { ConfirmModal } from '../ui/ConfirmModal';
import { SkeletonCard } from '../ui/Skeleton';
import { Badge } from '../ui/v2/Badge';
import { Alert } from '../ui/v2/PageParts';
import { PolicyDetail } from './PolicyDetail';
import { PolicyEditor } from './PolicyEditor';
import { policiesKey, usePolicies } from './usePolicies';

type Editing = { readonly policy?: Policy } | null;
const SMALL = 'btn !min-h-8 !px-2.5 !py-1';

function PolicyRow({ orgId, policy, onEdit, onDelete }: Readonly<{ orgId: string; policy: Policy; onEdit: () => void; onDelete: () => void }>) {
  const [open, setOpen] = useState(false);
  return (
    <li data-testid="policy-row" className="rounded-[10px] border border-border-primary bg-surface-card p-3.5">
      <div className="flex flex-wrap items-center gap-2.5">
        <b className="flex-1 text-[13px]">{policy.name}</b>
        <Badge>{policy.managed ? 'Built-in' : 'Custom'}</Badge>
        {policy.denyBearing && <Badge tone="bad">deny</Badge>}
        <button type="button" className={SMALL} aria-expanded={open} aria-label={`View ${policy.name}`} onClick={() => setOpen(!open)}>View</button>
        {!policy.managed && <button type="button" className={SMALL} aria-label={`Edit ${policy.name}`} onClick={onEdit}>Edit</button>}
        {!policy.managed && <button type="button" className={`${SMALL} !border-bad-border !text-bad-text`} aria-label={`Delete ${policy.name}`} onClick={onDelete}>Delete</button>}
      </div>
      {open && <PolicyDetail orgId={orgId} policy={policy} />}
    </li>
  );
}

// The org's policies: the built-in ones, which are read-only, and its own, which an Owner or Admin writes.
export function PoliciesSection({ orgId }: Readonly<{ orgId: string }>) {
  const client = useQueryClient();
  const policies = usePolicies(orgId);
  const [editing, setEditing] = useState<Editing>(null);
  const [deleting, setDeleting] = useState<Policy | null>(null);
  const [refusal, setRefusal] = useState<string | null>(null);

  const remove = useMutation({
    mutationFn: (policy: Policy) => deletePolicy(orgId, policy.id),
    onSuccess: () => client.invalidateQueries({ queryKey: policiesKey(orgId) }),
    onError: (err) => setRefusal(serverErrorMessage(err, 'The policy was not deleted')),
  });
  const confirmDelete = () => {
    if (!deleting) return;
    const target = deleting;
    setDeleting(null);
    setRefusal(null);
    remove.mutate(target);
  };

  return (
    <section aria-label="Policies" className="flex flex-col gap-3.5" data-testid="policies-section">
      <div className="flex flex-wrap items-center gap-2.5">
        <h2 className="text-[15px] font-semibold">Policies</h2>
        {!editing && <button type="button" className="btn ml-auto" onClick={() => setEditing({})}>New policy</button>}
      </div>
      <p className="text-[13px] text-text-secondary">What each person or service account may do is the sum of the policies it holds. A Deny always wins over an Allow; anything not allowed is denied.</p>
      {editing && <PolicyEditor key={editing.policy?.id ?? 'new'} orgId={orgId} policy={editing.policy} onClose={() => setEditing(null)} />}
      {policies.isLoading && <SkeletonCard />}
      {policies.isError && <Alert>{serverErrorMessage(policies.error, 'The policies could not be loaded')}</Alert>}
      {refusal && <Alert>{refusal}</Alert>}
      <ul className="flex flex-col gap-2">
        {policies.data?.map((policy) => (
          <PolicyRow key={policy.id} orgId={orgId} policy={policy} onEdit={() => setEditing({ policy })} onDelete={() => setDeleting(policy)} />
        ))}
      </ul>
      <ConfirmModal open={deleting !== null} onClose={() => setDeleting(null)} onConfirm={confirmDelete} destructive confirmLabel="Delete"
        title="Delete policy" message={`Delete the policy ${deleting?.name ?? ''}? Nobody can hold it any more.`} />
    </section>
  );
}
