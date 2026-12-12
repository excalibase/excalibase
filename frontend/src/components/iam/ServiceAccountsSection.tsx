import { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Button } from '../Button';
import { serverErrorMessage } from '../../utils/serverError';
import {
  attachAccountPolicy, createAccount, deleteAccount, detachAccountPolicy, disableAccount, enableAccount, listAccountPolicies, listAccounts,
  type ServiceAccount,
} from '../../api/iam';
import { AccountKeys } from './AccountKeys';
import { AttachmentsPanel } from './AttachmentsPanel';
import { usePolicies } from './usePolicies';

const accountsKey = (orgId: string) => ['iam-accounts', orgId] as const;
const FIELD = 'px-3 py-2 bg-bg-secondary border border-border-primary rounded-lg text-sm text-text-primary';

function AccountDetail({ orgId, accountId }: Readonly<{ orgId: string; accountId: string }>) {
  const policies = usePolicies(orgId);
  return (
    <div className="mt-3 grid gap-4 md:grid-cols-2">
      <div>
        <h4 className="text-xs font-medium text-text-primary mb-2">Keys</h4>
        <AccountKeys orgId={orgId} accountId={accountId} />
      </div>
      <div>
        <h4 className="text-xs font-medium text-text-primary mb-2">Policies</h4>
        <AttachmentsPanel
          queryKey={['iam-account-policies', orgId, accountId]}
          policies={policies.data ?? []}
          load={() => listAccountPolicies(orgId, accountId)}
          attach={(change) => attachAccountPolicy(orgId, accountId, change)}
          detach={(change) => detachAccountPolicy(orgId, accountId, change)}
        />
      </div>
    </div>
  );
}

interface RowProps {
  readonly orgId: string;
  readonly account: ServiceAccount;
  readonly onToggle: () => void;
  readonly onDelete: () => void;
}

function AccountRow({ orgId, account, onToggle, onDelete }: RowProps) {
  const [open, setOpen] = useState(false);
  const disabled = Boolean(account.disabledAt);
  return (
    <li data-testid="service-account" className="p-3 bg-surface-card border border-border-primary rounded-lg">
      <div className="flex items-center gap-3">
        <span className="flex-1 font-medium text-sm text-text-primary">{account.name}</span>
        {disabled && <span className="px-2 py-0.5 rounded text-xs bg-yellow-500/20 text-yellow-400">Disabled</span>}
        <Button type="button" variant="secondary" aria-expanded={open} aria-label={`Manage ${account.name}`} onClick={() => setOpen(!open)}>Manage</Button>
        <Button type="button" variant="secondary" aria-label={`${disabled ? 'Enable' : 'Disable'} ${account.name}`} onClick={onToggle}>{disabled ? 'Enable' : 'Disable'}</Button>
        <Button type="button" variant="danger" aria-label={`Delete ${account.name}`} onClick={onDelete}>Delete</Button>
      </div>
      {open && <AccountDetail orgId={orgId} accountId={account.id} />}
    </li>
  );
}

// An org's service accounts: machine identities with keys and policies of their own.
export function ServiceAccountsSection({ orgId }: Readonly<{ orgId: string }>) {
  const client = useQueryClient();
  const accounts = useQuery({ queryKey: accountsKey(orgId), queryFn: () => listAccounts(orgId) });
  const [name, setName] = useState('');
  const [refusal, setRefusal] = useState<string | null>(null);

  const change = useMutation({
    mutationFn: (action: () => Promise<unknown>) => action(),
    onSuccess: () => client.invalidateQueries({ queryKey: accountsKey(orgId) }),
    onError: (err) => setRefusal(serverErrorMessage(err, 'The change was not made')),
  });
  const run = (action: () => Promise<unknown>) => {
    setRefusal(null);
    change.mutate(action);
  };
  const confirmDelete = (account: ServiceAccount) => {
    if (window.confirm(`Delete ${account.name}? Its keys stop working and it loses every policy.`)) run(() => deleteAccount(orgId, account.id));
  };
  const create = () => {
    run(async () => {
      await createAccount(orgId, name.trim());
      setName('');
    });
  };

  return (
    <div className="space-y-4" data-testid="service-accounts-section">
      <div className="flex flex-wrap items-end gap-2">
        <label className="text-xs text-text-secondary"><span>Account name</span>
          <input aria-label="Account name" value={name} onChange={(e) => setName(e.target.value)} className={`${FIELD} block`} />
        </label>
        <Button type="button" disabled={!name.trim() || change.isPending} onClick={create}>Create account</Button>
      </div>
      {accounts.isError && <p role="alert" className="text-sm text-red-400">{serverErrorMessage(accounts.error, 'The service accounts could not be loaded')}</p>}
      {refusal && <p role="alert" className="text-sm text-red-400">{refusal}</p>}
      {accounts.data?.length === 0 && <p className="text-sm text-text-secondary">No service accounts yet. A new one has no access and no key.</p>}
      <ul className="space-y-2">
        {accounts.data?.map((account) => (
          <AccountRow key={account.id} orgId={orgId} account={account} onDelete={() => confirmDelete(account)}
            onToggle={() => run(() => (account.disabledAt ? enableAccount(orgId, account.id) : disableAccount(orgId, account.id)))} />
        ))}
      </ul>
    </div>
  );
}
