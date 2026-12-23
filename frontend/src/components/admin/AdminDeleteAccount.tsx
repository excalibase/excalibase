import { useState } from 'react';
import { Button } from '../Button';
import { TypedConfirmDialog } from './v2/TypedConfirmDialog';
import { adminDeleteUser, refusedOrgs, type DeletionOrg, type DeletionProject } from '../../api/accountDelete';
import { serverErrorMessage } from '../../utils/serverError';
import { countOf } from '../../utils/plural';

export type AdminDeleteOutcome =
  | { readonly kind: 'deleted'; readonly email: string }
  | { readonly kind: 'pending'; readonly email: string }
  | { readonly kind: 'shared'; readonly email: string; readonly orgs: readonly DeletionOrg[] }
  | { readonly kind: 'refused'; readonly email: string; readonly message: string; readonly projects: readonly string[] };

interface Target {
  readonly id: string;
  readonly email: string;
  readonly status?: string;
}

function refusedProjects(err: unknown): string[] {
  const projects = (err as { response?: { data?: { projects?: unknown } } } | null)?.response?.data?.projects;
  return Array.isArray(projects) ? (projects as DeletionProject[]).map((project) => project.name) : [];
}

async function deleteAccount(target: Target): Promise<AdminDeleteOutcome> {
  try {
    const result = await adminDeleteUser(target.id);
    return { kind: result.status === 'pending' ? 'pending' : 'deleted', email: target.email };
  } catch (err) {
    const orgs = refusedOrgs(err);
    if (orgs.length > 0) return { kind: 'shared', email: target.email, orgs };
    return { kind: 'refused', email: target.email, message: serverErrorMessage(err, 'The account could not be deleted'), projects: refusedProjects(err) };
  }
}

const DESCRIPTION = 'The account is switched off and every credential it holds is revoked at once. The organizations it owns alone and their projects are deleted; audit, abuse records and the credit claim are kept.';
const SUSPENDED_NOTE = 'This account is suspended: once it is deleted, this address can then sign up again.';

// The platform admin's delete of one account (EXC-989), through the same deletion service as the holder's own:
// the address is typed out first, and the dialog closes on any answer, which the notice then explains.
export function AdminDeleteAccount({ target, onFinished, onCancel }: {
  readonly target: Target;
  readonly onFinished: (outcome: AdminDeleteOutcome) => void;
  readonly onCancel: () => void;
}) {
  const [busy, setBusy] = useState(false);
  const confirm = async () => {
    setBusy(true);
    const outcome = await deleteAccount(target);
    setBusy(false);
    onFinished(outcome);
  };
  return (
    <TypedConfirmDialog
      title={`Delete ${target.email}`}
      description={target.status === 'suspended' ? `${DESCRIPTION} ${SUSPENDED_NOTE}` : DESCRIPTION}
      word={target.email}
      confirmLabel="Delete account"
      danger
      busy={busy}
      onConfirm={() => void confirm()}
      onCancel={onCancel}
    />
  );
}

const orgLabel = (org: DeletionOrg) => `${org.name} (${countOf(org.otherMembers, 'other member')})`;
const projectsNote = (projects: readonly string[]) => (projects.length > 0 ? ' (' + projects.join(', ') + ')' : '');

function outcomeText(outcome: AdminDeleteOutcome): string {
  switch (outcome.kind) {
    case 'deleted':
      return `${outcome.email} was deleted.`;
    case 'pending':
      return `${outcome.email} is switched off and its credentials are revoked. The account is removed once the projects of the organizations it owned alone are deleted.`;
    case 'shared':
      return `${outcome.email} was not deleted: it owns organizations with other members, ${outcome.orgs.map(orgLabel).join(', ')}. `
        + 'Their ownership must move to another Owner first.';
    case 'refused':
      return `${outcome.email} was not deleted: ${outcome.message}${projectsNote(outcome.projects)}.`;
  }
}

export function AdminDeleteOutcomeNotice({ outcome, onDismiss }: { readonly outcome: AdminDeleteOutcome; readonly onDismiss: () => void }) {
  const failed = outcome.kind === 'shared' || outcome.kind === 'refused';
  return (
    <div data-testid="admin-delete-outcome" role={failed ? 'alert' : 'status'}
      className={`flex items-start justify-between gap-3 rounded-lg border px-4 py-3 text-sm ${failed ? 'border-bad-border bg-bad-surface text-bad-text' : 'border-border-primary bg-surface-card text-text-primary'}`}>
      <p>{outcomeText(outcome)}</p>
      <Button size="sm" variant="ghost" onClick={onDismiss}>Dismiss</Button>
    </div>
  );
}
