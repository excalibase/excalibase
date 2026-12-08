import { useState, type ReactNode } from 'react';
import { DeleteDatabaseModal } from './DeleteDatabaseModal';
import { useFeatureEnabled } from '../../hooks/useDeploymentMode';
import { useDeprovisionDatabase } from '../../hooks/useProvisioning';
import { projectOperationMessage } from '../../hooks/projectFollow';
import type { DatabaseInstance } from '../../types';

const deleteMessage = (projectId: string): string =>
  `This stops "${projectId}" now and permanently deletes it after 7 days. An org owner can cancel until then.`;

// The delete a page offers for a database (EXC-946). With more than one database per project off, it is the
// confirm box it always was. With it on, it is DeleteDatabaseModal: it reads the project, names the database and
// what stays, and says to the server whether it told the user this is the project's last database.
export function useDatabaseDeletion(onDeleted?: () => void) {
  const { enabled } = useFeatureEnabled('multidatabase');
  const deprovision = useDeprovisionDatabase();
  const [pending, setPending] = useState<string | null>(null);

  const run = async (target: { projectId: string; lastDatabase?: boolean }) => {
    try {
      await deprovision.mutateAsync(target);
      onDeleted?.();
    } catch (err) {
      alert(projectOperationMessage(err, `${target.projectId} was not scheduled for deletion`));
    } finally {
      setPending(null);
    }
  };

  const requestDelete = async (projectId: string) => {
    if (enabled) {
      setPending(projectId);
      return;
    }
    if (
      confirm(
        `Delete ${projectId}? It is stopped now and permanently deleted after 7 days; an org owner can cancel until then.`,
      )
    ) {
      await run({ projectId });
    }
  };

  const modal: ReactNode = enabled && (
    <DeleteDatabaseModal
      open={pending !== null}
      project={{ projectId: pending ?? '' } as DatabaseInstance}
      legacyMessage={deleteMessage(pending ?? '')}
      onClose={() => setPending(null)}
      onConfirm={(told) => run({ projectId: pending ?? '', ...told })}
      loading={deprovision.isPending}
    />
  );
  return { requestDelete, modal, deprovision };
}
