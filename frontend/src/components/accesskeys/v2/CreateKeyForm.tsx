import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { listMyOrgs } from '../../../api/orgs';
import { useInstances } from '../../../hooks/useProvisioning';
import { useCreateAccessToken, type TokenAccess } from '../../../api/accessTokens';
import { keyErrorText, toIssuedKey, type IssuedKey } from '../../../api/accessKeys';
import { useKeyPolicies } from '../../../api/keyPolicies';
import { Field } from '../../services/v2/add/Field';
import { listedProjects } from '../../../utils/deletionState';

// An access key must expire, so there is no "never" here.
const EXPIRY_OPTIONS = [
  { value: '7d', label: '7 days' },
  { value: '30d', label: '30 days' },
  { value: '90d', label: '90 days' },
  { value: '365d', label: '1 year' },
];

interface Props {
  readonly owner: string;
  readonly onCancel: () => void;
  // True while the create request is in flight, so the dialog around the form can refuse to close.
  readonly onBusy: (busy: boolean) => void;
  readonly onCreated: (key: IssuedKey, policyName?: string) => void;
}

// The Create access key dialog's form: the fields the key has always had, in the board's layout.
export function CreateKeyForm({ owner, onCancel, onBusy, onCreated }: Props) {
  const createKey = useCreateAccessToken();
  const projects = useInstances();
  const memberOrgs = useQuery({ queryKey: ['my-orgs'], queryFn: listMyOrgs, staleTime: 60_000 });
  const keyPolicies = useKeyPolicies();
  const [name, setName] = useState('');
  const [access, setAccess] = useState<TokenAccess>('read');
  const [projectId, setProjectId] = useState('');
  const [expiresIn, setExpiresIn] = useState('90d');
  const [policyId, setPolicyId] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [nameError, setNameError] = useState<string | undefined>();
  const policy = keyPolicies.options.find((option) => option.id === policyId);
  // A key with a policy works in that policy's org only, so no other org's project can be bound to it.
  const offered = listedProjects(projects.data ?? [])
    .filter((p) => memberOrgs.data?.some((org) => org.id === p.orgId))
    .filter((p) => !policy || p.orgId === policy.orgId);

  const choosePolicy = (id: string) => {
    setPolicyId(id);
    const chosen = keyPolicies.options.find((option) => option.id === id);
    if (chosen && projects.data?.find((p) => p.projectId === projectId)?.orgId !== chosen.orgId) setProjectId('');
  };

  const submit = async (event: React.FormEvent) => {
    event.preventDefault();
    const trimmed = name.trim();
    setError(null);
    setNameError(undefined);
    if (!trimmed) {
      setNameError('Give the key a name so you can recognise it later.');
      return;
    }
    // A chosen policy that left the offered list stops the create: dropping it would mint a broader key.
    if (policyId && !policy) {
      setPolicyId('');
      setError('The policy you chose is no longer available. Pick a policy again or choose No policy.');
      return;
    }
    // The same for a chosen project that left the list: without it the key would work in every project.
    if (projectId && !offered.some((p) => p.projectId === projectId)) {
      setProjectId('');
      setError('The project you chose is no longer available. Pick a project again or choose all of them.');
      return;
    }
    onBusy(true);
    try {
      const created = await createKey.mutateAsync({ name: trimmed, access, expiresIn, projectId, policyId });
      const issued = toIssuedKey(created);
      createKey.reset();
      onCreated(issued, policy?.name);
    } catch (err) {
      setError(keyErrorText(err, 'Could not create the key'));
    } finally {
      onBusy(false);
    }
  };

  return (
    <form aria-label="Create access key" onSubmit={(event) => { void submit(event); }} className="flex flex-col gap-3.5 px-5 py-4 text-[13px]">
      <div className="flex flex-wrap gap-3">
        <Field id="key-name" label="Key name" className="flex-[2_1_240px]" error={nameError}>
          <input id="key-name" className="inp" value={name} maxLength={100} onChange={(e) => setName(e.target.value)} placeholder="storefront seed" />
        </Field>
        <Field id="key-access" label="Access" className="flex-[1_1_160px]">
          <select id="key-access" className="inp" value={access} onChange={(e) => setAccess(e.target.value as TokenAccess)}>
            <option value="read">Read only</option>
            <option value="write">Read and write</option>
          </select>
        </Field>
        <Field id="key-expires" label="Expires" className="flex-[1_1_140px]">
          <select id="key-expires" className="inp" value={expiresIn} onChange={(e) => setExpiresIn(e.target.value)}>
            {EXPIRY_OPTIONS.map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}
          </select>
        </Field>
      </div>
      <div className="flex flex-wrap gap-3">
        {keyPolicies.offered && (
          <Field id="key-policy" label="Narrow with a policy (optional)" className="flex-[2_1_240px]"
            error={keyPolicies.failed ? 'Could not load your policies. You can still create a key without one.' : undefined}>
            <select id="key-policy" className="inp" value={policyId} disabled={keyPolicies.loading} onChange={(e) => choosePolicy(e.target.value)}>
              {keyPolicies.loading ? <option value="">Loading policies...</option> : <option value="">No policy: your own access</option>}
              {keyPolicies.options.map((o) => <option key={o.id} value={o.id}>{o.name} ({o.orgName})</option>)}
            </select>
          </Field>
        )}
        <Field id="key-project" label="Project" className="flex-[2_1_240px]">
          <select id="key-project" className="inp" value={projectId} onChange={(e) => setProjectId(e.target.value)}>
            <option value="">{policy ? `All projects in ${policy.orgName}` : 'All your projects'}</option>
            {offered.map((p) => <option key={p.projectId} value={p.projectId}>{p.projectName || p.projectId}</option>)}
          </select>
        </Field>
      </div>
      <p className="text-xs text-text-secondary">
        The key belongs to {owner} and gets your permissions; a policy chosen here can only remove permissions, never add them. Every key must expire.
        You can hold 2 active keys, so you can rotate without downtime.
      </p>
      {error && <p role="alert" className="rounded-lg border border-bad-border bg-bad-surface px-3 py-2 text-bad-text">{error}</p>}
      <div className="flex justify-end gap-2">
        <button type="button" className="btn" disabled={createKey.isPending} onClick={onCancel}>Cancel</button>
        <button type="submit" className="pri" disabled={createKey.isPending}>Create key</button>
      </div>
    </form>
  );
}
