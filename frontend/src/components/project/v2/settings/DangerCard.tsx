import { useCancelDeletion, useSetDeletionProtection } from '../../../../hooks/useProvisioning';
import { useKnownSiblings } from '../../../../api/projectDatabases';
import { useOrgAccess } from '../../../../hooks/useOrgAccess';
import { useAuthStore } from '../../../../stores/auth-store';
import { projectOperationMessage } from '../../../../hooks/projectFollow';
import { DELETION_PROTECTED_REASON } from '../../../../utils/deletionProtection';
import { serverErrorMessage } from '../../../../utils/serverError';
import { formatInstant } from '../../../../utils/instant';
import type { DatabaseInstance } from '../../../../types';
import { PageSection } from '../ProjectPage';

// Why a control is off for someone whose role or policies do not allow it.
const NOT_ALLOWED = 'Your role in this organization does not allow this.';
const NOTE = 'text-xs text-text-secondary';

interface Props {
  readonly project: DatabaseInstance;
  readonly protectedFromDeletion: boolean;
  readonly onDelete: () => void;
  readonly deleting: boolean;
  readonly deleteError: unknown;
}

function graceNote(several: ReturnType<typeof useKnownSiblings>, project: DatabaseInstance): string {
  if (several) {
    return `Deleting stops the database ${several.self.name} and takes it offline now, and permanently removes its data 7 days later. The project ${several.container.name} and its other databases stay. Until then an org owner can cancel. Kept backups are purged 14 days after that.`;
  }
  if (project.noDatabase === true) {
    return 'Deleting takes its containers offline now and permanently removes the project, with its files, 7 days later. Until then an org owner can cancel.';
  }
  return 'Deleting stops this project and takes its containers offline now, and permanently removes its data 7 days later. Until then an org owner can cancel. Kept backups are purged 14 days after that.';
}

// Deletion protection, deletion and its 7-day grace.
export function DangerCard({ project, protectedFromDeletion, onDelete, deleting, deleteError }: Props) {
  const { can } = useOrgAccess(project.orgId);
  const platformAdmin = useAuthStore((s) => s.user?.role === 'platform_admin');
  // The server's own answer for this person; the API still refuses what it refuses.
  const mayDelete = platformAdmin || can('project:Delete');
  const mayProtect = platformAdmin || can('project:SetDeletionProtection');
  const setProtection = useSetDeletionProtection();
  const siblings = useKnownSiblings(project.projectId);
  const several = siblings !== undefined && siblings.others.length > 0 ? siblings : undefined;
  return (
    <PageSection id="settings-danger" title="Danger zone" tone="danger">
      {deleting && <p role="status" data-testid="delete-pending" className={NOTE}>Stopping the project for deletion: taking a backup, then stopping the database. This can take a few minutes.</p>}
      {deleteError != null && !deleting && (
        <p role="alert" data-testid="delete-error" className="break-words text-xs text-bad-text">
          The project was not scheduled for deletion: {projectOperationMessage(deleteError, 'the request was refused')}
        </p>
      )}
      {project.status === 'PENDING_DELETION' ? <DeletionScheduled project={project} /> : (
        <>
          <p className={NOTE} data-testid="deletion-grace-note">{graceNote(several, project)}</p>
          <p className={NOTE} data-testid="deletion-protection-state">
            {protectedFromDeletion ? DELETION_PROTECTED_REASON : 'Deletion protection is off. Any org admin can delete this project.'}
          </p>
          {setProtection.error != null && (
            <p role="alert" data-testid="deletion-protection-error" className="break-words text-xs text-bad-text">{serverErrorMessage(setProtection.error, 'Deletion protection was not changed')}</p>
          )}
          <div className="flex flex-wrap gap-2">
            <button type="button" className="btn" data-testid="deletion-protection-btn" disabled={setProtection.isPending || !mayProtect} title={mayProtect ? undefined : NOT_ALLOWED}
              onClick={() => setProtection.mutate({ projectId: project.projectId, enabled: !protectedFromDeletion })}>
              {protectedFromDeletion ? 'Turn off deletion protection' : 'Turn on deletion protection'}
            </button>
            <button type="button" className="dng" data-testid="delete-project-btn" disabled={protectedFromDeletion || !mayDelete} title={mayDelete ? undefined : NOT_ALLOWED} onClick={onDelete}>
              {several ? `Delete database ${several.self.name}` : 'Delete project'}
            </button>
          </div>
        </>
      )}
    </PageSection>
  );
}

function DeletionScheduled({ project }: { readonly project: DatabaseInstance }) {
  const cancel = useCancelDeletion();
  return (
    <div data-testid="deletion-scheduled" className="space-y-3">
      <p className={NOTE}>
        This project is scheduled for deletion on {project.deletionDueAt ? formatInstant(project.deletionDueAt) : 'its due date'}.{' '}
        {project.noDatabase === true
          ? 'Its containers are stopped and its files kept until then. An org owner can cancel; resume each container afterwards.'
          : 'Its database and containers are stopped and its data kept until then. An org owner can cancel; the project is then left paused, and each container is resumed on its own.'}
      </p>
      {project.deletionHeldBy ? (
        <output data-testid="deletion-held-by" className="block break-words text-xs text-warn-text">
          The deletion is due but waits for {project.deletionHeldBy}: this database runs alongside the project&apos;s apps, so it is deleted last.
          Delete {project.deletionHeldBy} first, or cancel this deletion.
        </output>
      ) : null}
      {cancel.error != null && (
        <p role="alert" data-testid="cancel-deletion-error" className="break-words text-xs text-bad-text">
          {projectOperationMessage(cancel.error, 'The deletion could not be cancelled; retry the request.')}
        </p>
      )}
      <button type="button" className="btn" data-testid="cancel-deletion-btn" disabled={cancel.isPending} onClick={() => cancel.mutate(project.projectId)}>Cancel deletion</button>
    </div>
  );
}
