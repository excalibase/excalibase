import { useState } from 'react';
import { pausedSentence, stoppedPartWay } from '../../../../utils/pausedSentence';
import { usePauseProject, useResumeProject } from '../../../../hooks/useProvisioning';
import { projectOperationMessage } from '../../../../hooks/projectFollow';
import { formatInstant } from '../../../../utils/instant';
import type { DatabaseInstance } from '../../../../types';
import { PauseEffects, PauseQuestion } from './PauseDatabase';
import { PageSection } from '../ProjectPage';
import { RoleGate } from '../../../shared/RoleGate';

// Pause and resume; the pre-pause backup runs on the server.
export function LifecycleCard({ project }: { readonly project: DatabaseInstance }) {
  const pause = usePauseProject();
  const resume = useResumeProject();
  const [asking, setAsking] = useState(false);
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
          {projectOperationMessage(failure, 'The database could not be changed')}
        </p>
      )}
      <RoleGate projectId={project.projectId} need="admin" what="pausing and resuming the database" className="space-y-3">
        {paused ? (
          <>
            <p className="text-xs text-text-secondary">
              {stopped ?? pausedSentence(project)}
              {project.lastActiveAt && <> Last active: {formatInstant(project.lastActiveAt)}.</>}
            </p>
            <button type="button" className="pri" data-testid="resume-project-btn" disabled={resume.isPending} onClick={() => resume.mutate(project.projectId)}>Resume database</button>
          </>
        ) : (
          <>
            <p className="text-xs text-text-secondary">This stops the database, not the apps of the project. A backup is taken first, and you can resume at any time.</p>
            <PauseEffects />
            <button type="button" className="btn" data-testid="pause-project-btn" disabled={pause.isPending || project.status !== 'ACTIVE'} onClick={() => setAsking(true)}>Pause database</button>
            <PauseQuestion
              project={project}
              open={asking}
              onClose={() => setAsking(false)}
              onConfirm={() => { setAsking(false); pause.mutate({ projectId: project.projectId }); }}
            />
          </>
        )}
      </RoleGate>
    </PageSection>
  );
}
