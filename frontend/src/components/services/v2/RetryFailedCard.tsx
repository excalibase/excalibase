import { useState } from 'react';
import { Loader2, RotateCcw } from 'lucide-react';
import { projectOperationMessage } from '../../../hooks/projectFollow';
import { useFeatureEnabled, useStudioV2 } from '../../../hooks/useDeploymentMode';
import { useProjectRole } from '../../../hooks/useProjectRole';
import { useRetryFailedProject } from '../../../hooks/useProvisioning';
import type { DatabaseInstance } from '../../../types';
import { ConfirmModal } from '../../ui/ConfirmModal';
import { card } from './sections';

const CONNECTION_CHANGES =
  'Retrying builds a new database. It gets a new database name and user, so your connection string changes.';
const PASSWORD_SHOWN_ONCE = ' It also gets a new owner password, shown once.';
const DEFAULTS_KEPT =
  ' Pooler and parameter-group settings go back to the plan defaults. Your maintenance window and network settings are kept.';

// Whether the person may be offered a retry: a failed database, an admin, and both flags on.
function useMayRetry(project: DatabaseInstance): boolean {
  const { canAdmin } = useProjectRole(project.projectId);
  const { enabled: retryOn } = useFeatureEnabled('failedretry');
  const { enabled: v2On } = useStudioV2();
  const failed = project.currentStage === 'FAILED' && !project.noDatabase && !project.restoredFromProjectId;
  return failed && canAdmin && retryOn && v2On;
}

export function RetryFailedCard({ project }: { readonly project: DatabaseInstance }) {
  const may = useMayRetry(project);
  const retry = useRetryFailedProject(project.projectId);
  const { enabled: oneTimePassword } = useFeatureEnabled('onetimecredentials');
  const [asking, setAsking] = useState(false);
  const password = retry.data?.password;
  // The row stops being FAILED as soon as the build starts, so the password is
  // shown whatever the stage is, until the person says they have it.
  if (!may && !password) return null;
  // A password still on screen blocks another attempt: a second one would replace it before it was copied.
  const building = retry.isPending || project.status === 'PROVISIONING' || password != null;
  const confirm = () => {
    setAsking(false);
    retry.mutate();
  };
  return (
    <section aria-labelledby="db-retry" className={card}>
      <h3 id="db-retry" className="text-sm font-semibold text-text-primary">{may ? 'Build this database again' : 'Your new database password'}</h3>
      {may && (
        <p className="text-sm text-text-secondary">
          The first attempt did not finish. Your project, its apps and its settings are kept.
        </p>
      )}
      {retry.error != null && (
        <p role="alert" className="break-words text-xs text-red-400">
          {projectOperationMessage(retry.error, 'The database could not be built again')}
        </p>
      )}
      {password && (
        <div className="space-y-2 break-all text-sm text-text-secondary">
          <output className="block">
            New owner password, shown once: <code className="font-mono text-text-primary">{password}</code>
          </output>
          <button type="button" onClick={() => retry.reset()} className="rounded-lg border border-border px-3 py-1.5 text-xs text-text-primary hover:bg-surface-hover">
            I have copied it
          </button>
        </div>
      )}
      {may && (
        <button
          type="button"
          onClick={() => setAsking(true)}
          disabled={building}
          className="inline-flex items-center gap-2 rounded-lg bg-purple-500 px-4 py-2 text-sm font-medium text-white hover:bg-purple-600 disabled:cursor-not-allowed disabled:opacity-50"
        >
          {building ? <Loader2 className="h-4 w-4 animate-spin" aria-hidden="true" /> : <RotateCcw className="h-4 w-4" aria-hidden="true" />} Try again
        </button>
      )}
      <ConfirmModal
        open={asking}
        onClose={() => setAsking(false)}
        onConfirm={confirm}
        title="Build this database again?"
        message={CONNECTION_CHANGES + (oneTimePassword ? PASSWORD_SHOWN_ONCE : '') + DEFAULTS_KEPT}
        confirmLabel="Yes, build it again"
      />
    </section>
  );
}
