import { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Button } from '../Button';
import { serverErrorMessage } from '../../utils/serverError';
import { createAccountKey, listAccountKeys, revokeAccountKey, type CreatedServiceAccountKey } from '../../api/iam';
import { NewServiceKeyNotice } from './NewServiceKeyNotice';

const DEFAULT_DAYS = 90;
const FIELD = 'px-2 py-1.5 bg-bg-secondary border border-border-primary rounded text-xs text-text-primary';

function day(iso: string): string {
  return new Date(iso).toLocaleDateString();
}

// One account's keys. A created key's secret is kept in this component's state until it is closed, and never in a cache.
export function AccountKeys({ orgId, accountId }: Readonly<{ orgId: string; accountId: string }>) {
  const client = useQueryClient();
  const key = ['iam-account-keys', orgId, accountId];
  const keys = useQuery({ queryKey: key, queryFn: () => listAccountKeys(orgId, accountId) });
  const [name, setName] = useState('');
  const [days, setDays] = useState(DEFAULT_DAYS);
  const [created, setCreated] = useState<CreatedServiceAccountKey | null>(null);
  const [refusal, setRefusal] = useState<string | null>(null);

  const refresh = () => client.invalidateQueries({ queryKey: key });
  const mint = useMutation({
    // The secret goes to component state here and the mutation returns nothing, so the mutation cache never holds it.
    mutationFn: async () => {
      setCreated(await createAccountKey(orgId, accountId, { name: name.trim() || undefined, expiresInDays: days }));
    },
    onSuccess: () => {
      setName('');
      return refresh();
    },
    onError: (err) => setRefusal(serverErrorMessage(err, 'The key was not created')),
  });
  const revoke = useMutation({
    mutationFn: (keyId: string) => revokeAccountKey(orgId, accountId, keyId),
    onSuccess: refresh,
    onError: (err) => setRefusal(serverErrorMessage(err, 'The key was not revoked')),
  });
  const confirmRevoke = (keyId: string) => {
    if (!window.confirm(`Revoke key ${keyId}? Whatever uses it stops working at once.`)) return;
    setRefusal(null);
    revoke.mutate(keyId);
  };

  return (
    <div className="space-y-3" data-testid="account-keys">
      {created && <NewServiceKeyNotice created={created} onDone={() => setCreated(null)} />}
      {keys.isError && <p role="alert" className="text-xs text-red-400">{serverErrorMessage(keys.error, 'The keys could not be loaded')}</p>}
      {keys.data?.length === 0 && <p className="text-xs text-text-secondary">No keys yet.</p>}
      <ul className="space-y-1">
        {keys.data?.map((one) => (
          <li key={one.keyId} data-testid="account-key" className="flex flex-wrap items-center gap-3 text-xs text-text-secondary">
            <code className="text-text-primary">{one.keyId}</code>
            {one.name && <span>{one.name}</span>}
            <span>{one.status}</span>
            <span>expires {day(one.expiresAt)}</span>
            <span>{one.lastUsed ? `last used ${day(one.lastUsed)}` : 'never used'}</span>
            {one.status === 'active' && <Button type="button" variant="secondary" aria-label={`Revoke ${one.keyId}`} onClick={() => confirmRevoke(one.keyId)}>Revoke</Button>}
          </li>
        ))}
      </ul>
      {refusal && <p role="alert" className="text-xs text-red-400">{refusal}</p>}
      <div className="flex flex-wrap items-end gap-2">
        <label className="text-xs text-text-secondary"><span>Key name</span>
          <input aria-label="Key name" value={name} maxLength={128} onChange={(e) => setName(e.target.value)} className={`${FIELD} block`} />
        </label>
        <label className="text-xs text-text-secondary"><span>Days until it expires</span>
          <input aria-label="Days until it expires" type="number" min={1} max={365} value={days} onChange={(e) => setDays(Number(e.target.value))} className={`${FIELD} block w-24`} />
        </label>
        <Button type="button" disabled={mint.isPending} onClick={() => { setRefusal(null); mint.mutate(); }}>Create key</Button>
      </div>
    </div>
  );
}
