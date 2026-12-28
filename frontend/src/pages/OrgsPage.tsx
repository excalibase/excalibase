import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { useLocation, useSearchParams } from 'react-router-dom';
import { listMyOrgs } from '../api/orgs';
import { ErrorState } from '../components/ui/v2/ErrorState';
import { PageHeader } from '../components/ui/v2/PageParts';
import { LoadingRows } from '../components/project/v2/ProjectPage';
import { useDocumentTitle } from '../hooks/useDocumentTitle';
import { useOrgLifecycle } from '../hooks/useDeploymentMode';
import { serverErrorMessage } from '../utils/serverError';
import { NewOrgForm } from './org/NewOrgForm';
import { OrgList } from './org/OrgList';
import { READ_CHANGED_NOTHING } from '../components/containers/ReadFailed';

function OrgsBody({ onCreate, canCreate }: { readonly onCreate: () => void; readonly canCreate: boolean }) {
  const orgs = useQuery({ queryKey: ['orgs', 'mine'], queryFn: listMyOrgs });
  if (orgs.isLoading) return <LoadingRows label="Loading" />;
  if (orgs.isError) {
    return (
      <ErrorState title="Your organizations could not be loaded" onRetry={() => { void orgs.refetch(); }}>
        {serverErrorMessage(orgs.error, READ_CHANGED_NOTHING)}
      </ErrorState>
    );
  }
  if (!orgs.data || orgs.data.length === 0) {
    return (
      <div className="rounded-lg border border-dashed border-border-secondary px-4 py-10 text-center">
        <p className="mb-4 text-sm text-text-secondary">No organizations yet.</p>
        {canCreate && <button type="button" className="pri" onClick={onCreate}>Create Organization</button>}
      </div>
    );
  }
  return <OrgList orgs={orgs.data} />;
}

// Said once on arrival from an invite: which organization was joined, when the answer named it.
function JoinedNotice({ orgId }: { readonly orgId: string }) {
  const orgs = useQuery({ queryKey: ['orgs', 'mine'], queryFn: listMyOrgs });
  const org = orgs.data?.find((o) => o.id === orgId);
  return (
    <output data-testid="joined-org" className="block rounded-lg border border-border-primary bg-surface-card px-4 py-3 text-sm text-text-primary">
      {org ? `You joined ${org.name}${org.role ? ` as ${org.role}` : ''}.` : 'Your invite was accepted.'}
    </output>
  );
}

// Said once on arrival from leaving an organization.
function LeftNotice({ name }: { readonly name: string }) {
  return <output data-testid="left-org" className="block rounded-lg border border-border-primary bg-surface-card px-4 py-3 text-sm text-text-primary">You left {name}.</output>;
}

const inviteRefusals: Record<string, string> = {
  already_member: 'You are already a member of the organization that invite was for.',
  invite_paused: 'You are signed in, but you have not joined: this organization is not taking new people at the moment. Ask the person who invited you.',
};
const badInvite = 'You are signed in, but the invite was not accepted: it is invalid, expired, or was issued to a different email address. Sign in with the invited address, or ask for a new invite.';

// The sign-in worked and the invite it carried did not. The reason is a code from the address bar, so only
// sentences written here are shown.
function InviteRefusedNotice({ reason }: { readonly reason: string }) {
  return (
    <p role="alert" data-testid="invite-refused" className="rounded-lg border border-border-primary bg-surface-card px-4 py-3 text-sm text-text-primary">
      {inviteRefusals[reason] ?? badInvite}
    </p>
  );
}

export function OrgsPage() {
  useDocumentTitle('Organizations');
  // ?new=1 (linked from the create-project form) opens the create form.
  const [searchParams] = useSearchParams();
  const arrival = useLocation().state as { joinedOrgId?: string; inviteError?: string; leftOrg?: string } | null;
  const joinedOrgId = arrival?.joinedOrgId;
  const wantsCreate = searchParams.get('new') === '1';
  const [showCreate, setShowCreate] = useState(wantsCreate);
  const [linked, setLinked] = useState(wantsCreate);
  // The link can be followed while this page is already open: the form opens when ?new=1 appears.
  if (wantsCreate !== linked) {
    setLinked(wantsCreate);
    if (wantsCreate) setShowCreate(true);
  }
  // A self-hosted install has the one organization it was set up with; its server refuses a second with 405.
  const { offered: canCreate } = useOrgLifecycle();

  return (
    <div data-testid="orgs-page" className="mx-auto flex w-full max-w-3xl flex-col gap-[18px]">
      <PageHeader
        title="Organizations"
        description="Manage your organizations and projects"
        actions={canCreate ? <button type="button" className="pri" onClick={() => setShowCreate(true)}>New Organization</button> : undefined}
      />
      {joinedOrgId !== undefined && <JoinedNotice orgId={joinedOrgId} />}
      {arrival?.leftOrg !== undefined && <LeftNotice name={arrival.leftOrg} />}
      {arrival?.inviteError !== undefined && <InviteRefusedNotice reason={arrival.inviteError} />}
      {!canCreate && (
        <p data-testid="orgs-single-org" className="text-sm text-text-secondary">
          This install has one organization. To join it, ask its admin for an invite.
        </p>
      )}
      {canCreate && showCreate && <NewOrgForm onCancel={() => setShowCreate(false)} />}
      <OrgsBody canCreate={canCreate} onCreate={() => setShowCreate(true)} />
    </div>
  );
}
