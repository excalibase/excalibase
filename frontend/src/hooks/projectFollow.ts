import { api } from '../api/client';
import { DELETION_CONTINUES, deletionUnfinished } from '../utils/pausedSentence';
import type { DatabaseInstance } from '../types';

// EXC-473: a pause (backup first), a resume and the stop before a deletion's
// grace period take minutes. Studio asks the server not to wait for them and
// reads the project until it shows the outcome.

export const RESPOND_ASYNC = { headers: { Prefer: 'respond-async' } };
export const PROJECT_FOLLOW_MS = 3000;
// The server bounds a pause and a resume itself; this only stops the page waiting.
const FOLLOW_LIMIT_MS = 20 * 60 * 1000;

// A project operation the server reports as not completed, in its words.
export class ProjectOperationError extends Error {}

export type ProjectOperation = 'pause' | 'resume' | 'deletion';

const DONE: Record<ProjectOperation, string> = {
  pause: 'PAUSED',
  resume: 'ACTIVE',
  deletion: 'PENDING_DELETION',
};

// The failure is cleared when the operation starts, so one seen while
// following belongs to it.
function outcome(operation: ProjectOperation, project: DatabaseInstance): 'pending' | 'done' {
  if (project.status === DONE[operation]) return 'done';
  // The server finishes this deletion by itself: waiting on the page or asking again adds nothing.
  if (operation === 'deletion' && deletionUnfinished(project) && (project.failureReason || project.failureKind)) {
    throw new ProjectOperationError(DELETION_CONTINUES);
  }
  if (project.failureReason || project.failureKind) {
    // A customer's answer carries a kind and no text.
    throw new ProjectOperationError(project.failureMessage ?? project.failureReason ?? `The ${operation} did not complete. Try again in a moment.`);
  }
  if (project.status === 'DELETING' && project.deletionError) throw new ProjectOperationError(project.deletionError);
  return 'pending';
}

const unseen = (operation: ProjectOperation): string =>
  `Studio cannot see how far the ${operation} is. It may still be running; reload the page to see its state.`;

// No answer, or a server that could not give one just now: the operation goes on, so Studio asks again.
const isLost = (status: number | undefined): boolean => status === undefined || status === 408 || status === 429 || status >= 500;

// null: a project torn down at once is gone, which ends its deletion. undefined: this answer was lost.
async function readProject(projectId: string, operation: ProjectOperation): Promise<DatabaseInstance | null | undefined> {
  try {
    return (await api.get<DatabaseInstance>(`/provision/${projectId}`)).data || undefined;
  } catch (err) {
    const status = (err as { response?: { status?: number } } | null)?.response?.status;
    if (operation === 'deletion' && status === 404) return null;
    if (isLost(status)) return undefined;
    throw new ProjectOperationError(unseen(operation));
  }
}

const sleep = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms));

export async function followProject(
  projectId: string,
  operation: ProjectOperation,
  intervalMs: number,
): Promise<DatabaseInstance> {
  const deadline = Date.now() + FOLLOW_LIMIT_MS;
  let seen = true;
  while (Date.now() < deadline) {
    const project = await readProject(projectId, operation);
    if (project === null) return { projectId, status: 'DELETED' } as DatabaseInstance;
    seen = project !== undefined;
    if (project && outcome(operation, project) === 'done') return project;
    await sleep(intervalMs);
  }
  throw new ProjectOperationError(
    seen ? `The ${operation} has not finished after 20 minutes; the project's status shows where it is.` : unseen(operation),
  );
}

// Follows an operation the server accepted (202); an answer that already
// carries the outcome is returned as it is.
export async function settleProject(
  projectId: string,
  operation: ProjectOperation,
  response: { status: number; data: { status?: string } },
  intervalMs: number,
): Promise<{ status?: string }> {
  if (response.status !== 202 || response.data.status === DONE[operation]) return response.data;
  return followProject(projectId, operation, intervalMs);
}

// The words to show for a failed operation: the server's refusal or the
// failure it recorded.
export function projectOperationMessage(err: unknown, fallback: string): string {
  if (err instanceof ProjectOperationError) return err.message;
  const message = (err as { response?: { data?: { error?: unknown } } } | null)?.response?.data?.error;
  return typeof message === 'string' && message.trim() !== '' ? message : fallback;
}
