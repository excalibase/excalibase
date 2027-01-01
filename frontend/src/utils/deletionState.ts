import type { ProjectContainer } from '../api/projectContainers';

// A project scheduled for deletion can still be brought back; once its removal has begun it cannot, also when a
// step of the removal failed. From then on no list of the customer's projects names it.
const BEGUN = new Set(['DELETING', 'BACKUPS_PENDING_DELETE', 'DEPROVISIONED', 'DELETED']);

interface WithStatus { readonly status: string }

export const isScheduledForDeletion = (project: WithStatus): boolean => project.status === 'PENDING_DELETION';

export const hasDeletionBegun = (project: WithStatus): boolean => BEGUN.has(project.status);

export const listedProjects = <T extends WithStatus>(projects: readonly T[]): T[] => projects.filter((project) => !hasDeletionBegun(project));

// A project container goes with the last of its services.
export const listedContainers = (containers: readonly ProjectContainer[]): ProjectContainer[] =>
  listedProjects(containers).filter(({ services }) => services.length === 0 || listedProjects(services).length > 0);
