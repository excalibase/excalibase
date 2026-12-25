import type { DatabaseInstance } from '../types';

// EXC-1171: a restore that was interrupted leaves its project RESTORING at this step for ever, with a sentence in
// failureMessage that says what to do. Nothing is still running, so nothing may spin.
const INTERRUPTED_STEP = 'RESTORE_INTERRUPTED';
const FALLBACK = 'The restore did not finish. Backups and the project settings show what can be done.';

export const isRestoreInterrupted = (project: Pick<DatabaseInstance, 'status'> & { readonly currentStep?: string }): boolean =>
  project.status === 'RESTORING' && project.currentStep === INTERRUPTED_STEP;

export const restoreInterruptedSentence = (project: Pick<DatabaseInstance, 'failureMessage'>): string =>
  project.failureMessage ?? FALLBACK;

export const STOPPED_RESTORE_DELETE =
  'The restore did not finish. Deleting removes it at once: there is no 7-day wait and it cannot be undone.';

export const backupsPath = (projectId: string): string => `/project/${projectId}/operations/backups`;
