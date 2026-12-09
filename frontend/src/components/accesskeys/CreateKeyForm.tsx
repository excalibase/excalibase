import { useState, type RefObject } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Loader2 } from 'lucide-react';
import { Button } from '../Button';
import { listMyOrgs } from '../../api/orgs';
import { useInstances } from '../../hooks/useProvisioning';
import { useCreateAccessToken, type TokenAccess } from '../../api/accessTokens';
import { keyErrorText, toIssuedKey, type IssuedKey } from '../../api/accessKeys';

// An access key must expire, so there is no "never" here.
const EXPIRY_OPTIONS = [
  { value: '7d', label: '7 days' },
  { value: '30d', label: '30 days' },
  { value: '90d', label: '90 days' },
  { value: '365d', label: '1 year' },
];

const FIELD = 'px-3 py-2 bg-bg-secondary border border-border-primary rounded-lg text-text-primary w-full sm:w-auto';

export function CreateKeyForm({ nameRef, onCreated, onError }: {
  readonly nameRef: RefObject<HTMLInputElement>;
  readonly onCreated: (key: IssuedKey) => void;
  readonly onError: (message: string | null) => void;
}) {
  const createKey = useCreateAccessToken();
  const projects = useInstances();
  const memberOrgs = useQuery({ queryKey: ['member-orgs'], queryFn: listMyOrgs, staleTime: 60_000 });
  const offered = (projects.data ?? []).filter((p) => memberOrgs.data?.some((org) => org.id === p.orgId));
  const [name, setName] = useState('');
  const [access, setAccess] = useState<TokenAccess>('read');
  const [projectId, setProjectId] = useState('');
  const [expiresIn, setExpiresIn] = useState('90d');

  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    const trimmed = name.trim();
    if (!trimmed) {
      onError('Give the key a name so you can recognise it later.');
      return;
    }
    onError(null);
    try {
      const created = await createKey.mutateAsync({ name: trimmed, access, expiresIn, projectId });
      const issued = toIssuedKey(created);
      createKey.reset();
      onCreated(issued);
      setName('');
    } catch (err) {
      onError(keyErrorText(err, 'Could not create the key'));
    }
  };

  return (
    <form onSubmit={submit} className="flex flex-wrap items-end gap-3 min-w-0">
      <div className="w-full sm:w-auto">
        <label htmlFor="key-name" className="block text-sm text-text-secondary mb-1">Key name</label>
        <input id="key-name" ref={nameRef} value={name} maxLength={100} onChange={(e) => setName(e.target.value)}
          className={FIELD} placeholder="storefront seed" />
      </div>
      <div className="w-full sm:w-auto">
        <label htmlFor="key-access" className="block text-sm text-text-secondary mb-1">Access</label>
        <select id="key-access" value={access} onChange={(e) => setAccess(e.target.value as TokenAccess)} className={FIELD}>
          <option value="read">Read only</option>
          <option value="write">Read and write</option>
        </select>
      </div>
      <div className="w-full sm:w-auto">
        <label htmlFor="key-project" className="block text-sm text-text-secondary mb-1">Project</label>
        <select id="key-project" value={projectId} onChange={(e) => setProjectId(e.target.value)} className={FIELD}>
          <option value="">All your projects</option>
          {offered.map((p) => <option key={p.projectId} value={p.projectId}>{p.projectName || p.projectId}</option>)}
        </select>
      </div>
      <div className="w-full sm:w-auto">
        <label htmlFor="key-expires" className="block text-sm text-text-secondary mb-1">Expires</label>
        <select id="key-expires" value={expiresIn} onChange={(e) => setExpiresIn(e.target.value)} className={FIELD}>
          {EXPIRY_OPTIONS.map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}
        </select>
      </div>
      <Button type="submit" disabled={createKey.isPending} className="flex items-center gap-2">
        {createKey.isPending && <Loader2 className="w-4 h-4 animate-spin" />}
        Create access key
      </Button>
    </form>
  );
}
