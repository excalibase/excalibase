import { useState } from 'react';
import { Link } from 'react-router-dom';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Loader2 } from 'lucide-react';
import { Button } from '../Button';
import { listOrgMembers, type OrgMember } from '../../api/orgs';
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

// "custom" is someone with policies and no member row, who cannot take ownership.
const CUSTOM_ROLE = 'custom';

const accessOf = (member: OrgMember) => `${member.email} (${member.role === CUSTOM_ROLE ? 'custom access' : member.role})`;

// Said before a handover and after it: a handover does not lower the person who makes it. With orgId the page is linked.
export function StaysOwner({ orgId }: { readonly orgId?: string }) {
  const page = 'Access (IAM)';
  return (
    <>
      You stay an Owner until another Owner changes that on the organization&apos;s{' '}
      {orgId ? <Link to={`/orgs/${encodeURIComponent(orgId)}?tab=members`} className="text-purple-400 hover:underline">{page}</Link> : page} page, under Users.
    </>
  );
}

// Who keeps the org from being deleted with the account, and the way out besides handing it over.
function WhoHasAccess({ orgId, others }: { readonly orgId: string; readonly others: readonly OrgMember[] }) {
  const canTake = others.some((member) => member.role !== CUSTOM_ROLE);
  return (
    <div className="space-y-1 text-sm text-text-secondary">
      <p data-testid="transfer-others">Also has access: {others.map(accessOf).join(', ')}.</p>
      {!canTake && (
        <p data-testid="transfer-nobody" className="text-warn-text">
          People with custom access cannot take ownership. To hand it over, one of them needs a role for the whole organization and no deny policy: under Edit policies on the members page, detach any policy marked deny and attach a built-in role for the whole organization.
        </p>
      )}
      <p>
        To delete this organization with your account instead,{' '}
        <Link to={`/orgs/${encodeURIComponent(orgId)}?tab=members`} className="text-purple-400 hover:underline">remove everyone else</Link> first.
      </p>
    </div>
  );
}

// Hands a shared org to another member, which is what unblocks the account's deletion.
// Any active member can take over and is made Owner.
export function TransferOwnership({ org, twoStepOn, onTransferred }: TransferOwnershipProps) {
  const client = useQueryClient();
  const ownId = useAuthStore((state) => state.user?.id);
  const members = useQuery({ queryKey: ['org-members', org.id], queryFn: () => listOrgMembers(org.id) });
  const [target, setTarget] = useState('');
  const [reauth, setReauth] = useState(EMPTY_REAUTH);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const others = (members.data ?? []).filter((member) => member.userId !== ownId);
  const eligible = others.filter((member) => member.role !== CUSTOM_ROLE);

  const submit = async (event: React.FormEvent) => {
    event.preventDefault();
    setBusy(true);
    setError(null);
    try {
      await transferOrgOwnership(org.id, { userId: target, ...toProof(reauth) });
      // The organization page keeps these for a while, and both have just changed.
      void client.invalidateQueries({ queryKey: ['org', org.id] });
      void client.invalidateQueries({ queryKey: ['org-members', org.id] });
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
      {others.length > 0 && <WhoHasAccess orgId={org.id} others={others} />}
      {eligible.length > 0 && (
        <form className="space-y-2" onSubmit={(event) => void submit(event)}>
          <label className="block text-sm text-text-secondary">
            <span>New owner</span>
            <select className={`mt-1 block ${FIELD_CLASS}`} value={target} onChange={(event) => setTarget(event.target.value)}>
              <option value="">Choose a member</option>
              {eligible.map((member) => <option key={member.userId} value={member.userId}>{member.email}</option>)}
            </select>
          </label>
          <ReauthFields value={reauth} onChange={setReauth} twoStepOn={twoStepOn}
            passwordHint="Signed up with Google or GitHub and never set a password? Set one through the reset link on the sign-in page first, then come back to transfer 7 days later: ownership stays put for 7 days after a change of password, email or two-step sign-in." />
          <p data-testid="transfer-stays-owner" className="text-sm text-text-secondary"><StaysOwner /></p>
          <Button type="submit" disabled={busy || target === '' || reauth.password === ''}>
            {busy && <Loader2 className="h-4 w-4 animate-spin" aria-hidden="true" />} Transfer ownership
          </Button>
          {error && <p role="alert" className="text-bad-text">{error}</p>}
        </form>
      )}
    </div>
  );
}
