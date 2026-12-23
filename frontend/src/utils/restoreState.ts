import type { DatabaseInstance } from '../types';

// EXC-1171: a restore that was interrupted leaves its project RESTORING at this step for ever, with a sentence in
// failureMessage that says what to do. Nothing is still running, so nothing may spin.
const INTERRUPTED_STEP = 'RESTORE_INTERRUPTED';
const FALLBACK = 'The restore did not finish. Backups and the project settings show what can be done.';

export const isRestoreInterrupted = (project: Pick<DatabaseInstance, 'status'> & { readonly currentStep?: string }): boolean =>
  project.status === 'RESTORING' && project.currentStep === INTERRUPTED_STEP;

export const restoreInterruptedSentence = (project: Pick<DatabaseInstance, 'failureMessage'>): string =>
  project.failureMessage ?? FALLBACK;

export const backupsPath = (projectId: string): string => `/project/${projectId}/operations/backups`;
