import { useState } from 'react';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { Button } from '../Button';
import { serverErrorMessage } from '../../utils/serverError';
import { deletePolicy, type Policy } from '../../api/iam';
import { PolicyDetail } from './PolicyDetail';
import { PolicyEditor } from './PolicyEditor';
import { policiesKey, usePolicies } from './usePolicies';

type Editing = { readonly policy?: Policy } | null;

function PolicyRow({ orgId, policy, onEdit, onDelete }: Readonly<{ orgId: string; policy: Policy; onEdit: () => void; onDelete: () => void }>) {
  const [open, setOpen] = useState(false);
  return (
    <li data-testid="policy-row" className="p-3 bg-surface-card border border-border-primary rounded-lg">
      <div className="flex items-center gap-3">
        <span className="flex-1 font-medium text-sm text-text-primary">{policy.name}</span>
        <span className="px-2 py-0.5 rounded text-xs bg-bg-secondary text-text-secondary">{policy.managed ? 'Built-in' : 'Custom'}</span>
        {policy.denyBearing && <span className="px-2 py-0.5 rounded text-xs bg-red-500/20 text-red-400">deny</span>}
        <Button type="button" variant="secondary" aria-expanded={open} aria-label={`View ${policy.name}`} onClick={() => setOpen(!open)}>View</Button>
        {!policy.managed && <Button type="button" variant="secondary" aria-label={`Edit ${policy.name}`} onClick={onEdit}>Edit</Button>}
        {!policy.managed && <Button type="button" variant="danger" aria-label={`Delete ${policy.name}`} onClick={onDelete}>Delete</Button>}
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
  const [refusal, setRefusal] = useState<string | null>(null);

  const remove = useMutation({
    mutationFn: (policy: Policy) => deletePolicy(orgId, policy.id),
    onSuccess: () => client.invalidateQueries({ queryKey: policiesKey(orgId) }),
    onError: (err) => setRefusal(serverErrorMessage(err, 'The policy was not deleted')),
  });
  const confirmDelete = (policy: Policy) => {
    if (!window.confirm(`Delete the policy ${policy.name}? Nobody can hold it any more.`)) return;
    setRefusal(null);
    remove.mutate(policy);
  };

  return (
    <div className="space-y-4" data-testid="policies-section">
      <div className="flex items-center justify-between">
        <p className="text-sm text-text-secondary">What each person or service account may do is the sum of the policies it holds.</p>
        {!editing && <Button type="button" onClick={() => setEditing({})}>New policy</Button>}
      </div>
      {editing && <PolicyEditor key={editing.policy?.id ?? 'new'} orgId={orgId} policy={editing.policy} onClose={() => setEditing(null)} />}
      {policies.isError && <p role="alert" className="text-sm text-red-400">{serverErrorMessage(policies.error, 'The policies could not be loaded')}</p>}
      {refusal && <p role="alert" className="text-sm text-red-400">{refusal}</p>}
      <ul className="space-y-2">
        {policies.data?.map((policy) => (
          <PolicyRow key={policy.id} orgId={orgId} policy={policy} onEdit={() => setEditing({ policy })} onDelete={() => confirmDelete(policy)} />
        ))}
      </ul>
    </div>
  );
}
