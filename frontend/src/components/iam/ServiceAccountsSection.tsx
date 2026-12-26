import { Fragment, useState } from 'react';
import { Link } from 'react-router-dom';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { serverErrorMessage } from '../../utils/serverError';
import {
  attachAccountPolicy, createAccount, deleteAccount, detachAccountPolicy, disableAccount, enableAccount, listAccountKeys, listAccountPolicies, listAccounts,
  type ServiceAccount,
} from '../../api/iam';
import { ConfirmModal } from '../ui/ConfirmModal';
import { SkeletonTable } from '../ui/Skeleton';
import { Badge } from '../ui/v2/Badge';
import { Alert } from '../ui/v2/PageParts';
import { AccountKeys } from './AccountKeys';
import { AttachmentsPanel } from './AttachmentsPanel';
import { usePolicies } from './usePolicies';
import { formatInstant } from '../../utils/instant';

const accountsKey = (orgId: string) => ['iam-accounts', orgId] as const;
const TH = 'px-3 py-2.5 font-medium';
const SMALL = 'btn !min-h-8 !px-2.5 !py-1';

function AccountDetail({ orgId, accountId }: Readonly<{ orgId: string; accountId: string }>) {
  const policies = usePolicies(orgId);
  return (
    <div className="grid gap-4 p-3 md:grid-cols-2">
      <div>
        <h4 className="mb-2 text-xs font-medium text-text-primary">Keys</h4>
        <AccountKeys orgId={orgId} accountId={accountId} />
      </div>
      <div>
        <h4 className="mb-2 text-xs font-medium text-text-primary">Policies</h4>
        <AttachmentsPanel
          orgId={orgId}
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

// The policies, the live keys and the last use of one account: the columns of the board. They read the queries the detail panel writes, so a change there shows here.
function AccountFacts({ orgId, accountId }: Readonly<{ orgId: string; accountId: string }>) {
  const policies = usePolicies(orgId);
  const held = useQuery({ queryKey: ['iam-account-policies', orgId, accountId], queryFn: () => listAccountPolicies(orgId, accountId) });
  const keys = useQuery({ queryKey: ['iam-account-keys', orgId, accountId], queryFn: () => listAccountKeys(orgId, accountId) });
  const nameOf = (id: string) => policies.data?.find((p) => p.id === id)?.name ?? id;
  const live = keys.data?.filter((k) => k.status === 'active') ?? [];
  const used = (keys.data ?? []).map((k) => k.lastUsed).filter((v): v is string => Boolean(v)).sort().at(-1);
  return (
    <>
      <td className="px-3 py-2.5">
        {held.data?.length === 0 && <span className="text-xs text-text-secondary">None</span>}
        <span className="flex flex-wrap gap-1">
          {held.data?.map((one) => (
            <span key={`${one.policy}@${one.scope}`} className="rounded-full border border-border-secondary px-2 py-0.5 text-xs text-text-secondary">{nameOf(one.policy)}{one.scope === '*' ? '' : ` (${one.scope})`}</span>
          ))}
        </span>
      </td>
      <td className="px-3 py-2.5">{keys.data ? `${live.length} active` : '…'}</td>
      <td className="px-3 py-2.5 text-text-secondary">{keys.data ? (used ? formatInstant(used) : 'Never used') : '…'}</td>
    </>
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
    <Fragment>
      <tr data-testid="service-account" className="border-t border-border-primary align-top">
        <td className="px-3 py-2.5"><b>{account.name}</b> {disabled && <Badge tone="warn">Disabled</Badge>}</td>
        <AccountFacts orgId={orgId} accountId={account.id} />
        <td className="whitespace-nowrap px-3 py-2.5 text-right">
          <div className="flex justify-end gap-1.5">
            <button type="button" className={SMALL} aria-expanded={open} aria-label={`Manage ${account.name}`} onClick={() => setOpen(!open)}>Manage</button>
            <button type="button" className={SMALL} aria-label={`${disabled ? 'Enable' : 'Disable'} ${account.name}`} onClick={onToggle}>{disabled ? 'Enable' : 'Disable'}</button>
            <button type="button" className={`${SMALL} !border-bad-border !text-bad-text`} aria-label={`Delete ${account.name}`} onClick={onDelete}>Delete</button>
          </div>
        </td>
      </tr>
      {open && <tr className="border-t border-border-primary bg-bg-secondary"><td colSpan={5}><AccountDetail orgId={orgId} accountId={account.id} /></td></tr>}
    </Fragment>
  );
}

// An org's service accounts: machine identities with keys and policies of their own.
export function ServiceAccountsSection({ orgId }: Readonly<{ orgId: string }>) {
  const client = useQueryClient();
  const accounts = useQuery({ queryKey: accountsKey(orgId), queryFn: () => listAccounts(orgId) });
  const [name, setName] = useState('');
  const [creating, setCreating] = useState(false);
  const [deleting, setDeleting] = useState<ServiceAccount | null>(null);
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
  const confirmDelete = () => {
    if (!deleting) return;
    const target = deleting;
    setDeleting(null);
    run(() => deleteAccount(orgId, target.id));
  };
  const create = (event: React.FormEvent) => {
    event.preventDefault();
    run(async () => {
      await createAccount(orgId, name.trim());
      setName('');
      setCreating(false);
    });
  };

  return (
    <section aria-label="Service accounts" className="flex flex-col gap-2.5" data-testid="service-accounts-section">
      <div className="flex flex-wrap items-center gap-2.5">
        <h2 className="text-[15px] font-semibold">Service accounts</h2>
        <button type="button" className="btn ml-auto" aria-expanded={creating} onClick={() => setCreating(!creating)}>New service account</button>
      </div>
      <p className="text-[13px] text-text-secondary">Identities for CI, scripts and AI tools. They have no password; they sign in with keys made here. Your own <Link to="/account/tokens" className="text-purple-400 hover:text-purple-300">access keys</Link> are separate.</p>
      {creating && (
        <form onSubmit={create} className="flex flex-wrap items-end gap-2 rounded-[10px] border border-border-primary bg-surface-card p-4 text-[13px]">
          <label className="flex flex-col gap-1.5">Account name
            <input aria-label="Account name" className="inp" value={name} onChange={(e) => setName(e.target.value)} />
          </label>
          <button type="submit" className="pri" disabled={!name.trim() || change.isPending}>Create account</button>
        </form>
      )}
      {accounts.isLoading && <SkeletonTable rows={2} cols={4} />}
      {accounts.isError && <Alert>{serverErrorMessage(accounts.error, 'The service accounts could not be loaded')}</Alert>}
      {refusal && <Alert>{refusal}</Alert>}
      {accounts.data?.length === 0 && <p className="text-[13px] text-text-secondary">No service accounts yet. A new one has no access and no key.</p>}
      {!!accounts.data?.length && (
        <div className="relative overflow-x-auto rounded-[10px] border border-border-primary">
          <table className="w-full min-w-[44rem] border-collapse text-[13px]">
            <thead><tr className="bg-surface-card text-left text-text-secondary"><th className={TH}>Name</th><th className={TH}>Attached policies</th><th className={TH}>Active keys</th><th className={TH}>Last used</th><th className={TH}><span className="sr-only">Actions</span></th></tr></thead>
            <tbody>
              {accounts.data.map((account) => (
                <AccountRow key={account.id} orgId={orgId} account={account} onDelete={() => setDeleting(account)}
                  onToggle={() => run(() => (account.disabledAt ? enableAccount(orgId, account.id) : disableAccount(orgId, account.id)))} />
              ))}
            </tbody>
          </table>
        </div>
      )}
      <ConfirmModal open={deleting !== null} onClose={() => setDeleting(null)} onConfirm={confirmDelete} destructive confirmLabel="Delete"
        title="Delete service account" message={`Delete ${deleting?.name ?? ''}? Its keys stop working and it loses every policy.`} />
    </section>
  );
}
