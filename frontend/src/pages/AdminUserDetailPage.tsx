import { useState } from 'react';
import { LoadingRows } from '../components/project/v2/ProjectPage';
import { useQueryClient } from '@tanstack/react-query';
import { Link, Navigate, useParams } from 'react-router-dom';
import { Button } from '../components/Button';
import { ReasonDialog } from '../components/admin/ReasonDialog';
import { SuspendReasonCode, type SuspendReasonCodeValue } from '../components/admin/SuspendReasonCode';
import { SuspendResultNotice } from '../components/admin/SuspendResultNotice';
import { AccountStatusBadge } from '../components/admin/AccountStatusBadge';
import { OrgsCard, ProfileCard, ProjectsCard, RecentAuditCard, SignInCard, SuspensionCard, TrustCard } from '../components/admin/user/UserDetailSections';
import { ResetTwoStepCard } from '../components/admin/user/ResetTwoStepCard';
import { useAccountAction, useUserDetail } from '../hooks/useAdminConsole';
import { useRetrySuspension } from '../hooks/useRetrySuspension';
import type { SuspendResult } from '../api/adminConsole';
import { countOf } from '../utils/plural';
import { serverErrorMessage } from '../utils/serverError';
import { refreshAdmin } from '../components/admin/v2/adminRows';
import { useAuthStore } from '../stores/auth-store';
import { AdminDeleteAccount, AdminDeleteOutcomeNotice, type AdminDeleteOutcome } from '../components/admin/AdminDeleteAccount';

const BACK = '/admin?tab=users';

// "Users › the account", as on the board; the link back keeps its older name for assistive technology.
function Breadcrumb({ account }: { readonly account?: string }) {
  return (
    <nav aria-label="Breadcrumb" className="flex items-center gap-1.5 text-[13px] text-text-secondary">
      <Link to={BACK} aria-label="Back to users" className="text-purple-400 hover:underline">Users</Link>
      {account && <><span aria-hidden="true">›</span><span className="text-text-primary">{account}</span></>}
    </nav>
  );
}

function AccountAction({ suspended, appsGivenUp, onOpen, onDelete }: {
  readonly suspended: boolean;
  // Apps the last release could not start; the same click tries them again.
  readonly appsGivenUp: number;
  readonly onOpen: (action: 'suspend' | 'unsuspend') => void;
  // Set only while accountdelete is on (EXC-989).
  readonly onDelete?: () => void;
}) {
  return (
    <div className="flex gap-2">
      {suspended
        ? <Button size="sm" variant="secondary" onClick={() => onOpen('unsuspend')}>Unsuspend account</Button>
        : <Button size="sm" variant="danger" onClick={() => onOpen('suspend')}>Suspend account</Button>}
      {!suspended && appsGivenUp > 0 && <Button size="sm" variant="secondary" onClick={() => onOpen('unsuspend')}>Start {countOf(appsGivenUp, 'app')} again</Button>}
      {onDelete && <Button size="sm" variant="danger" onClick={onDelete}>Delete account</Button>}
    </div>
  );
}

// One account for the platform admin: who they are, how far they are trusted,
// what they own, why they were suspended, and what was done to them. The two
// actions are the console's own endpoints, and each asks for a written reason
// in a confirmation before anything is sent.
export function AdminUserDetailPage() {
  const role = useAuthStore((state) => state.user?.role);
  // Only a platform admin reads accounts; the server answers anyone else as if the page did not exist.
  if (role !== 'platform_admin') return <Navigate to="/" replace />;
  return <AccountDetail />;
}

function AccountDetail() {
  const { userId = '' } = useParams();
  const ownId = useAuthStore((state) => state.user?.id);
  const { data, isLoading, error } = useUserDetail(userId);
  const suspend = useAccountAction('suspend');
  const unsuspend = useAccountAction('unsuspend');
  const [confirming, setConfirming] = useState<'suspend' | 'unsuspend' | null>(null);
  const [reasonCode, setReasonCode] = useState<SuspendReasonCodeValue>('other');
  const [result, setResult] = useState<SuspendResult | null>(null);
  const mutation = confirming === 'unsuspend' ? unsuspend : suspend;
  const rerun = useRetrySuspension(setResult);
  const [deleting, setDeleting] = useState(false);
  const client = useQueryClient();
  const [deleted, setDeleted] = useState<AdminDeleteOutcome | null>(null);

  if (isLoading) return <LoadingRows label="Loading" />;
  if (error || !data) {
    const missing = (error as { response?: { status?: number } } | null)?.response?.status === 404;
    return (
      <div className="mx-auto max-w-5xl space-y-3">
        <Breadcrumb />
        {/* An admin delete purges at once, so the refetch after it answers 404: keep the outcome, not "not found". */}
        {deleted
          ? <AdminDeleteOutcomeNotice outcome={deleted} onDismiss={() => setDeleted(null)} />
          : <p role="alert" className="text-sm text-bad-text">{missing ? 'That account was not found.' : serverErrorMessage(error, 'The account could not be read')}</p>}
      </div>
    );
  }

  const { profile, suspension } = data;
  const isStaff = profile.role.startsWith('platform_');
  const open = (action: 'suspend' | 'unsuspend') => { mutation.reset(); setConfirming(action); };
  const confirm = async (reason: string) => {
    if (!confirming) return;
    const done = await mutation.mutateAsync({ userId: profile.id, reason, reasonCode: confirming === 'suspend' ? reasonCode : undefined }).catch(() => null);
    if (done) {
      setResult(done);
      rerun.remember({ action: confirming, userId: profile.id, reason, reasonCode: confirming === 'suspend' ? reasonCode : undefined });
      setConfirming(null);
    }
  };
  const actions = isStaff ? null : <AccountAction suspended={suspension.suspended} appsGivenUp={suspension.appsGivenUp ?? 0} onOpen={open} onDelete={() => setDeleting(true)} />;
  const word = confirming === 'unsuspend' ? 'Unsuspend' : 'Suspend';

  return (
    <div className="mx-auto max-w-5xl space-y-4" data-testid="admin-user-detail">
      <Breadcrumb account={profile.email} />
      <div className="flex flex-wrap items-center gap-3">
        <h1 className="min-w-0 break-words text-xl font-semibold text-text-primary">{profile.email}</h1>
        <AccountStatusBadge status={profile.status} />
      </div>
      {deleted && <AdminDeleteOutcomeNotice outcome={deleted} onDismiss={() => setDeleted(null)} />}
      {result && <SuspendResultNotice result={result} onDismiss={() => setResult(null)} onRetry={rerun.retry} retrying={rerun.retrying} retryError={rerun.error} />}
      <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
        <ProfileCard profile={profile} />
        <TrustCard detail={data} />
        <div className="lg:col-span-2"><SuspensionCard detail={data} actions={actions} /></div>
        <OrgsCard orgs={data.orgs} />
        <ProjectsCard projects={data.projects} />
        <SignInCard methods={data.signIn} />
        {profile.id !== ownId && <ResetTwoStepCard userId={profile.id} />}
        <RecentAuditCard rows={data.audit} userId={profile.id} />
      </div>
      {deleting && (
        <AdminDeleteAccount target={profile} onCancel={() => setDeleting(false)}
          onFinished={(outcome) => { setDeleting(false); setDeleted(outcome); refreshAdmin(client); }} />
      )}
      {confirming && (
        <ReasonDialog
          title={`${word} ${profile.email}`}
          description={confirming === 'suspend' ? 'The account is blocked at once and its apps are scaled to zero.' : 'The account is reactivated and the apps the suspension stopped are resumed. If it asked to be deleted and is waiting: it gets 7 more days to cancel, never past day 20 after the request. Do not promise a mail: from day 9 the address can no longer be read, no new link is sent, and the first link stays the one that works.'}
          confirmLabel={word}
          danger={confirming === 'suspend'}
          busy={mutation.isPending}
          error={mutation.error ? serverErrorMessage(mutation.error, 'The request failed') : undefined}
          onConfirm={confirm}
          onCancel={() => setConfirming(null)}
        >
          {confirming === 'suspend' && <SuspendReasonCode value={reasonCode} onChange={setReasonCode} />}
        </ReasonDialog>
      )}
    </div>
  );
}
