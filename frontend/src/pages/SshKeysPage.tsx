import { useState } from 'react';
import { useRevokeSshKey, useSshKeys, type SshKey } from '../api/sshKeys';
import { AddSshKey, type AddOutcome } from '../components/sshkeys/AddSshKey';
import { SshKeyList } from '../components/sshkeys/SshKeyList';
import { ConfirmModal } from '../components/ui/ConfirmModal';
import { SkeletonTable } from '../components/ui/Skeleton';
import { Alert, PageHeader } from '../components/ui/v2/PageParts';
import { ErrorState } from '../components/ui/v2/ErrorState';
import { PAGE_CONTAINER_CLASS } from '../components/ui/v2/pageStyles';
import { useDocumentTitle } from '../hooks/useDocumentTitle';
import { serverErrorMessage } from '../utils/serverError';

const NOTICES: Record<AddOutcome['kind'], string> = {
  added: 'Key added. It can be used in about 10 seconds. Open your database, then Connect, to copy the SSH command.',
  mail: 'Check your mail: open the link we sent within 30 minutes to finish adding the key.',
};

// The person's own SSH keys (EXC-966): they open tunnels to the databases their account may use.
export function SshKeysPage() {
  useDocumentTitle('SSH keys');
  const list = useSshKeys();
  const revoke = useRevokeSshKey();
  const [adding, setAdding] = useState(false);
  const [outcome, setOutcome] = useState<AddOutcome | null>(null);
  const [removing, setRemoving] = useState<SshKey | null>(null);
  const [error, setError] = useState<string | null>(null);

  const remove = async () => {
    if (!removing) return;
    setError(null);
    setOutcome(null);
    try {
      await revoke.mutateAsync(removing.id);
    } catch (err) {
      setError(serverErrorMessage(err, 'Could not remove the key'));
    } finally {
      setRemoving(null);
    }
  };

  const add = <button type="button" className="pri" onClick={() => { setAdding(true); setOutcome(null); }}>Add SSH key</button>;
  const keys = list.data?.keys ?? [];

  return (
    <div className={PAGE_CONTAINER_CLASS} data-testid="ssh-keys-page">
      <PageHeader title="SSH keys" description="To reach your databases through an SSH tunnel" actions={!adding && list.data ? add : undefined} />
      <p className="text-[13px] text-text-secondary">
        A key opens a tunnel to a database and nothing else: it is not a shell, and it does not log you in to a server or to your apps.
      </p>
      {outcome && <output className="block rounded-lg border border-ok-border bg-ok-surface px-3 py-2 text-[13px] text-ok-text">{NOTICES[outcome.kind]}</output>}
      {error && <Alert>{error}</Alert>}
      {list.isLoading && <SkeletonTable rows={3} cols={3} />}
      {list.isError && <ErrorState title="Could not load your SSH keys" onRetry={() => { void list.refetch(); }}>{serverErrorMessage(list.error, 'Try again in a moment.')}</ErrorState>}
      {adding && list.data && (
        <AddSshKey byEmail={list.data.addConfirmation === 'email'} onCancel={() => setAdding(false)}
          onDone={(done) => { setAdding(false); setOutcome(done); }} />
      )}
      {list.data && keys.length === 0 && !adding && (
        <div className="rounded-[10px] border border-border-primary bg-surface-card p-6 text-[13px]">
          <p className="text-base font-semibold">No SSH keys yet</p>
          <p className="text-text-secondary">Add your public key to open a tunnel from your computer.</p>
        </div>
      )}
      {keys.length > 0 && <SshKeyList keys={keys} onRemove={setRemoving} />}
      <ConfirmModal open={removing !== null} onClose={() => setRemoving(null)} onConfirm={() => { void remove(); }}
        title="Remove SSH key" confirmLabel="Remove key" destructive loading={revoke.isPending}
        message={`Remove "${removing?.name ?? ''}"? It cannot open new tunnels, and open tunnels that use it are closed within about 30 seconds.`} />
    </div>
  );
}
