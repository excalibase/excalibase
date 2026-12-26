import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Loader2 } from 'lucide-react';
import { Button } from '../Button';
import { listOrgMembers } from '../../api/orgs';
import { transferOrgOwnership, type DeletionOrg } from '../../api/accountDelete';
import { useAuthStore } from '../../stores/auth-store';
import { serverErrorMessage } from '../../utils/serverError';
import { EMPTY_REAUTH, FIELD_CLASS, ReauthFields, toProof } from './ReauthFields';
import { countOf } from '../../utils/plural';

interface TransferOwnershipProps {
  readonly org: DeletionOrg;
  readonly twoStepOn: boolean;
  readonly onTransferred: () => void;
}

// Hands a shared org to another member, which is what unblocks the account's deletion.
// Any active member can take over and is made Owner.
export function TransferOwnership({ org, twoStepOn, onTransferred }: TransferOwnershipProps) {
  const ownId = useAuthStore((state) => state.user?.id);
  const members = useQuery({ queryKey: ['org-members', org.id], queryFn: () => listOrgMembers(org.id) });
  const [target, setTarget] = useState('');
  const [reauth, setReauth] = useState(EMPTY_REAUTH);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  // "custom" is someone with policies and no member row, who cannot take ownership.
  const others = (members.data ?? []).filter((member) => member.userId !== ownId && member.role !== 'custom');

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
      <p className="font-medium text-text-primary">{org.name} <span className="font-normal text-text-tertiary">({countOf(org.otherMembers, 'other member')})</span></p>
      {members.isLoading && <Loader2 className="h-4 w-4 animate-spin" aria-label="Loading members" />}
      {members.isError && <p role="alert" className="text-bad-text">Could not read the members of {org.name}.</p>}
      {members.isSuccess && others.length > 0 && (
        <form className="space-y-2" onSubmit={(event) => void submit(event)}>
          <label className="block text-sm text-text-secondary">
            <span>New owner</span>
            <select className={`mt-1 block ${FIELD_CLASS}`} value={target} onChange={(event) => setTarget(event.target.value)}>
              <option value="">Choose a member</option>
              {others.map((member) => <option key={member.userId} value={member.userId}>{member.email}</option>)}
            </select>
          </label>
          <ReauthFields value={reauth} onChange={setReauth} twoStepOn={twoStepOn}
            passwordHint="Signed up with Google or GitHub and never set a password? Set one through the reset link on the sign-in page first, then come back to transfer 7 days later: ownership stays put for 7 days after a change of password, email or two-step sign-in." />
          <Button type="submit" disabled={busy || target === '' || reauth.password === ''}>
            {busy && <Loader2 className="h-4 w-4 animate-spin" aria-hidden="true" />} Transfer ownership
          </Button>
          {error && <p role="alert" className="text-bad-text">{error}</p>}
        </form>
      )}
    </div>
  );
}
