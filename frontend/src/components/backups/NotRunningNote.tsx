import { ResumeButton } from '../../pages/home/ResumeButton';
import { stoppedPartWay } from '../../utils/pausedSentence';
import type { DatabaseInstance } from '../../types';

export type ProjectState = Pick<DatabaseInstance, 'status' | 'canResume' | 'failureMessage' | 'projectName'>;

const SENTENCES: Readonly<Record<string, string>> = {
  PAUSED: 'This database is paused. Resume it to restore into this project.',
  RESUMING: 'This database is being resumed. You can restore into this project once it is running.',
  PAUSING: 'This database is being paused. Once it is paused, resume it to restore into this project.',
};

// Why the server would refuse a restore into this project now, where pausing is the reason.
export function notRunningSentence(project: ProjectState | undefined): string | undefined {
  if (!project || !Object.hasOwn(SENTENCES, project.status)) return undefined;
  return stoppedPartWay(project) ?? SENTENCES[project.status];
}

export function NotRunningNote({ projectId, project }: { readonly projectId: string; readonly project: ProjectState }) {
  const resumable = project.status === 'PAUSED' || stoppedPartWay(project) !== undefined;
  return (
    <div data-testid="restore-not-running" className="ml-6 space-y-2 rounded-lg border border-amber-500/30 bg-amber-500/10 px-3 py-2 text-sm text-text-primary">
      <p role="status">{notRunningSentence(project)}</p>
      {/* Hidden, not removed, while it resumes: a resume that fails is still said afterwards. */}
      <span hidden={!resumable}>
        <ResumeButton projectId={projectId} name={project.projectName?.trim() || projectId} className="btn" />
      </span>
    </div>
  );
}
