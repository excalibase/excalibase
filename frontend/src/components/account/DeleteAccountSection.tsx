import { useEffect, useRef, useState } from 'react';
import { Link, useLocation, useNavigate } from 'react-router-dom';
import { useQuery } from '@tanstack/react-query';
import { Loader2, Trash2 } from 'lucide-react';
import { Button } from '../Button';
import { useAuthStore } from '../../stores/auth-store';
import { getDeletionPreview, refusedOrgs, requestAccountDeletion, type DeletionOrg, type DeletionPreview, type DeletionProject } from '../../api/accountDelete';
import { serverErrorMessage } from '../../utils/serverError';
import { formatInstant } from '../../utils/instant';
import { EMPTY_REAUTH, FIELD_CLASS, ReauthFields, toProof } from './ReauthFields';
import { AccountTimingChoice, DeleteNowWordsField, isDeleteNowWords } from './AccountTimingChoice';
import { StaysOwner, TransferOwnership } from './TransferOwnership';

export const DELETION_PREVIEW_KEY = ['account-deletion-preview'];
export const SCHEDULED_PATH = '/account/delete/scheduled';

const names = (items: ReadonlyArray<{ readonly name: string }>) => items.map((item) => item.name).join(', ');

function WhatHappens({ preview }: { readonly preview: DeletionPreview }) {
  return (
    <div className="space-y-2 text-text-secondary">
      <p>
        Your account is switched off at once: you are signed out everywhere, and your tokens, access keys and SSH keys stop working.
        We email you a cancel link that works for {preview.graceDays} days. After that the account is deleted for good.
      </p>
      <p>
        Deleted with it: the organizations you own alone
        {preview.soloOrgs.length > 0 ? ` (${names(preview.soloOrgs)})` : ' (none)'} and their projects
        {preview.projects.length > 0 ? ` (${names(preview.projects)})` : ''}, which get the usual project deletion grace.
      </p>
      <p>Kept: the audit log, abuse records, and the record that this address already claimed the sign-up credit.</p>
      {preview.teamKeys.length > 0 && (
        <p data-testid="delete-team-keys" className="text-warn-text">
          Keys you made that act in organizations you share stop working too: {names(preview.teamKeys)}.
        </p>
      )}
    </div>
  );
}

function ProjectLinks({ projects }: { readonly projects: readonly DeletionProject[] }) {
  return (
    <ul className="list-disc pl-5">
      {projects.map((project) => (
        <li key={project.id}><Link to={`/project/${encodeURIComponent(project.id)}/settings`} className="text-purple-400 hover:underline">{project.name}</Link></li>
      ))}
    </ul>
  );
}

interface BlockersProps {
  readonly preview: DeletionPreview;
  readonly twoStepOn: boolean;
  readonly onHandedOver: (org: DeletionOrg) => void;
}

function Blockers({ preview, twoStepOn, onHandedOver }: BlockersProps) {
  return (
    <div data-testid="delete-blocked" className="space-y-3">
      <p className="font-medium text-text-primary">Your account cannot be deleted yet:</p>
      {preview.lastAdmin && <p>You are the last platform admin. Make another account an admin first.</p>}
      {preview.sharedOrgs.length > 0 && (
        <div className="space-y-2">
          <p>You own organizations other people use. Hand each one to another active member first. That member becomes an Owner:</p>
          {preview.sharedOrgs.map((org) => <TransferOwnership key={org.id} org={org} twoStepOn={twoStepOn} onTransferred={() => onHandedOver(org)} />)}
        </div>
      )}
      {preview.protectedProjects.length > 0 && (
        <div>
          <p>Turn deletion protection off on these projects first:</p>
          <ProjectLinks projects={preview.protectedProjects} />
        </div>
      )}
      {preview.unscheduledProjects.length > 0 && (
        <div>
          <p>Delete these projects first; they cannot be scheduled for deletion with the account:</p>
          <ProjectLinks projects={preview.unscheduledProjects} />
        </div>
      )}
    </div>
  );
}

function DeleteForm({ twoStepOn, onRefused }: { readonly twoStepOn: boolean; readonly onRefused: () => void }) {
  const email = useAuthStore((state) => state.user?.email ?? '');
  const navigate = useNavigate();
  const [reauth, setReauth] = useState(EMPTY_REAUTH);
  const [typed, setTyped] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [mailed, setMailed] = useState(false);
  const [now, setNow] = useState(false);
  const [words, setWords] = useState('');
  // What was typed for one choice never confirms the other.
  const choose = (next: boolean) => {
    setNow(next);
    setWords('');
  };
  const confirmed = email !== '' && typed.trim().toLowerCase() === email.toLowerCase() && (!now || isDeleteNowWords(words));

  const submit = async (event: React.FormEvent) => {
    event.preventDefault();
    setBusy(true);
    setError(null);
    try {
      const outcome = await requestAccountDeletion({ ...toProof(reauth), confirm: typed.trim(), ...(now ? { confirmNow: words.trim() } : {}) });
      if (outcome.status === 'confirm_by_email') {
        setMailed(true);
        return;
      }
      // Every session ended with the request: the public page drops the signed-in state once it is shown.
      const state = outcome.status === 'deleting' ? { deleteNow: true, sessionEnded: true } : { dueAt: outcome.dueAt, sessionEnded: true };
      navigate(SCHEDULED_PATH, { replace: true, state });
    } catch (err) {
      setError(serverErrorMessage(err, 'Could not delete your account'));
      if (refusedOrgs(err).length > 0) onRefused();
    } finally {
      setBusy(false);
    }
  };

  if (mailed) {
    return (
      <p data-testid="delete-confirm-mailed" className="text-text-secondary">
        We emailed {email} a link to confirm the deletion. It works for 30 minutes, in this browser while you are signed in.
      </p>
    );
  }
  return (
    <form className="space-y-3" onSubmit={(event) => void submit(event)}>
      <AccountTimingChoice now={now} onChange={choose} />
      <ReauthFields value={reauth} onChange={setReauth} twoStepOn={twoStepOn}
        passwordHint="Signed up with Google or GitHub and never set a password? Leave it empty: we email you a link to confirm." />
      <label className="block text-sm text-text-secondary">
        <span>Type your email address, <span className="font-mono text-text-primary">{email}</span>, to confirm</span>
        <input className={`mt-1 block ${FIELD_CLASS}`} autoComplete="off" value={typed} onChange={(event) => setTyped(event.target.value)} />
      </label>
      {now && <DeleteNowWordsField value={words} onChange={setWords} />}
      <Button type="submit" variant="danger" disabled={busy || !confirmed}>
        {busy ? <Loader2 className="h-4 w-4 animate-spin" aria-hidden="true" /> : <Trash2 className="h-4 w-4" aria-hidden="true" />} {now ? 'Delete my account now' : 'Delete my account'}
      </Button>
      {error && <p role="alert" className="text-bad-text">{error}</p>}
    </form>
  );
}

function DeletionBody({ preview, twoStepOn, refresh, onHandedOver }: BlockersProps & { readonly refresh: () => void }) {
  if (preview.pendingDueAt) {
    return (
      <p data-testid="delete-pending" className="text-text-secondary">
        Your account is scheduled for deletion on {formatInstant(preview.pendingDueAt)}. To keep it, open the cancel link we emailed you before then.
      </p>
    );
  }
  if (preview.suspended) {
    return <p data-testid="delete-suspended" className="text-text-secondary">A suspended account cannot be deleted by its holder. Contact support.</p>;
  }
  return (
    <>
      <WhatHappens preview={preview} />
      {preview.canDelete
        ? <DeleteForm twoStepOn={twoStepOn} onRefused={refresh} />
        : <Blockers preview={preview} twoStepOn={twoStepOn} onHandedOver={onHandedOver} />}
    </>
  );
}

// The danger zone of the account security page (EXC-989). 
export function DeleteAccountSection({ twoStepOn }: { readonly twoStepOn: boolean }) {
  const preview = useQuery({ queryKey: DELETION_PREVIEW_KEY, queryFn: getDeletionPreview });
  // Kept here: the organization leaves the list of blockers as soon as it is handed over.
  const [handedOver, setHandedOver] = useState<readonly DeletionOrg[]>([]);
  // The handover is in here, far down the page: a link to it is brought into view once there is something to see.
  const section = useRef<HTMLElement>(null);
  const linked = useLocation().hash === '#delete-account';
  const loaded = preview.data !== undefined;
  useEffect(() => {
    if (linked && loaded) section.current?.scrollIntoView?.();
  }, [linked, loaded]);
  const onHandedOver = (org: DeletionOrg) => {
    setHandedOver((before) => [...before, org]);
    void preview.refetch();
  };
  return (
    <section ref={section} id="delete-account" aria-label="Delete account" data-testid="delete-account" className="space-y-3 rounded-[10px] border border-[#6b2a2a] bg-surface-card p-4 text-sm">
      <h2 className="text-[15px] font-semibold text-bad-text">Delete account</h2>
      {preview.isLoading && <Loader2 className="h-4 w-4 animate-spin" aria-label="Loading" />}
      {preview.isError && <p role="alert" className="text-bad-text">Could not read what deleting your account would remove.</p>}
      {handedOver.map((org) => (
        <p key={org.id} role="status" data-testid="transfer-done" className="text-text-primary">{org.name} was handed over. <StaysOwner orgId={org.id} /></p>
      ))}
      {preview.data && <DeletionBody preview={preview.data} twoStepOn={twoStepOn} refresh={() => void preview.refetch()} onHandedOver={onHandedOver} />}
    </section>
  );
}
