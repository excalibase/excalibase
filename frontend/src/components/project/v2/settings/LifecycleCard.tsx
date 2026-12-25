import { pausedSentence, stoppedPartWay } from '../../../../utils/pausedSentence';
import { usePauseProject, useResumeProject } from '../../../../hooks/useProvisioning';
import { projectOperationMessage } from '../../../../hooks/projectFollow';
import { formatInstant } from '../../../../utils/instant';
import type { DatabaseInstance } from '../../../../types';
import { PageSection } from '../ProjectPage';
import { RoleGate } from '../../../shared/RoleGate';

// Pause and resume; the pre-pause backup runs on the server.
export function LifecycleCard({ project }: { readonly project: DatabaseInstance }) {
  const pause = usePauseProject();
  const resume = useResumeProject();
  const failure = pause.error ?? resume.error;
  const stopped = stoppedPartWay(project);
  const paused = project.status === 'PAUSED' || stopped !== undefined;
  return (
    <PageSection id="settings-lifecycle" title="Lifecycle" testId="lifecycle-section">
      {(pause.isPending || resume.isPending) && (
        <p role="status" data-testid="lifecycle-pending" className="text-xs text-text-secondary">
          {pause.isPending
            ? 'Pausing: taking a backup, then stopping the database. This can take a few minutes.'
            : 'Resuming: starting the database. This can take a few minutes.'}
        </p>
      )}
      {failure != null && (
        <p role="alert" data-testid="lifecycle-error" className="break-words text-xs text-bad-text">
          {projectOperationMessage(failure, 'The project could not be changed')}
        </p>
      )}
      <RoleGate projectId={project.projectId} need="admin" what="pausing and resuming the project" className="space-y-3">
        {paused ? (
          <>
            <p className="text-xs text-text-secondary">
              {stopped ?? pausedSentence(project)}
              {project.lastActiveAt && <> Last active: {formatInstant(project.lastActiveAt)}.</>}
            </p>
            <button type="button" className="pri" data-testid="resume-project-btn" disabled={resume.isPending} onClick={() => resume.mutate(project.projectId)}>Resume project</button>
          </>
        ) : (
          <>
            <p className="text-xs text-text-secondary">Pause stops the database workload after taking a backup. Data persists; you can Resume anytime.</p>
            <button type="button" className="btn" data-testid="pause-project-btn" disabled={pause.isPending || project.status !== 'ACTIVE'} onClick={() => pause.mutate({ projectId: project.projectId })}>Pause project</button>
          </>
        )}
      </RoleGate>
    </PageSection>
  );
}
