import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Loader2 } from 'lucide-react';
import { Button } from '../Button';
import { listOrgMembers } from '../../api/orgs';
import { transferOrgOwnership, type DeletionOrg } from '../../api/accountDelete';
import { useAuthStore } from '../../stores/auth-store';
import { serverErrorMessage } from '../../utils/serverError';
import { EMPTY_REAUTH, FIELD_CLASS, ReauthFields, toProof } from './ReauthFields';

const OWNER = 'owner';

interface TransferOwnershipProps {
  readonly org: DeletionOrg;
  readonly twoStepOn: boolean;
  readonly onTransferred: () => void;
}

// Hands a shared org to another of its Owners, which is what unblocks the account's deletion.
// The server only accepts another Owner, so only they are offered.
export function TransferOwnership({ org, twoStepOn, onTransferred }: TransferOwnershipProps) {
  const ownId = useAuthStore((state) => state.user?.id);
  const members = useQuery({ queryKey: ['org-members', org.id], queryFn: () => listOrgMembers(org.id) });
  const [target, setTarget] = useState('');
  const [reauth, setReauth] = useState(EMPTY_REAUTH);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const others = (members.data ?? []).filter((member) => member.userId !== ownId);
  const owners = others.filter((member) => member.role === OWNER);
  const notOwners = others.filter((member) => member.role !== OWNER);

  const submit = async (event: React.FormEvent) => {
    event.preventDefault();
    setBusy(true);
    setError(null);
    try {
      await transferOrgOwnership(org.id, { userId: target, ...toProof(reauth) });
      onTransferred();
    } catch (err) {
      setError(serverErrorMessage(err, 'Could not transfer the organization'));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div data-testid={`transfer-${org.id}`} className="space-y-2 rounded-lg border border-border-primary p-3">
      <p className="font-medium text-text-primary">{org.name} <span className="font-normal text-text-tertiary">({org.otherMembers} other members)</span></p>
      {members.isLoading && <Loader2 className="h-4 w-4 animate-spin" aria-label="Loading members" />}
      {members.isError && <p role="alert" className="text-red-400">Could not read the members of {org.name}.</p>}
      {members.isSuccess && owners.length === 0 && (
        <p data-testid="transfer-no-owner" className="text-text-secondary">
          {org.name} has no other Owner yet. Only another Owner can take it over.
        </p>
      )}
      {members.isSuccess && owners.length > 0 && (
        <form className="space-y-2" onSubmit={(event) => void submit(event)}>
          <label className="block text-sm text-text-secondary">
            <span>New owner</span>
            <select className={`mt-1 block ${FIELD_CLASS}`} value={target} onChange={(event) => setTarget(event.target.value)}>
              <option value="">Choose an Owner</option>
              {owners.map((member) => <option key={member.userId} value={member.userId}>{member.email}</option>)}
            </select>
          </label>
          <ReauthFields value={reauth} onChange={setReauth} twoStepOn={twoStepOn} />
          <Button type="submit" disabled={busy || target === '' || reauth.password === ''}>
            {busy && <Loader2 className="h-4 w-4 animate-spin" aria-hidden="true" />} Transfer ownership
          </Button>
          {error && <p role="alert" className="text-red-400">{error}</p>}
        </form>
      )}
      {members.isSuccess && notOwners.length > 0 && (
        <p data-testid="transfer-not-owners" className="text-xs text-text-tertiary">
          Not Owners, so they cannot take it over: {notOwners.map((member) => member.email).join(', ')}.
        </p>
      )}
    </div>
  );
}
