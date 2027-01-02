import type { ProjectServices } from '../useProjectServices';
import { canSchedule, isAddingDatabase } from '../../../../utils/engine';
import { APPS_STAGE, FUNCTIONS_STAGE, MYSQL_STAGE, STAGE_WORDS, type StageNote } from '../../../../utils/stage';

// 'sibling' is another database beside the one the project has.
export type AddKind = 'database' | 'app' | 'site' | 'functions' | 'storage' | 'sibling';

export interface AddChoice {
  readonly kind: AddKind;
  readonly label: string;
  readonly detail: string;
  // What the footer button says for this choice.
  readonly cta: string;
  // Marked "Alpha" or "Beta" beside its name, with a sentence saying what that means.
  readonly mark?: StageNote;
}

const ALL: readonly AddChoice[] = [
  { kind: 'database', label: 'Database', detail: `Postgres, MySQL (${STAGE_WORDS[MYSQL_STAGE.stage]}) or DocumentDB. Postgres gets an instant GraphQL and REST API. One step.`, cta: 'Create database' },
  { kind: 'app', label: 'App from an image', detail: 'Run a container your CI builds. Next: image, port and variables.', cta: 'Continue', mark: APPS_STAGE },
  { kind: 'site', label: 'Static site', detail: 'Upload a build folder or connect a repo.', cta: 'Continue' },
  { kind: 'functions', label: 'Function', detail: 'An edge function on a URL or a schedule.', cta: 'Continue', mark: FUNCTIONS_STAGE },
  { kind: 'storage', label: 'Storage bucket', detail: 'Files with public or signed links. S3 compatible. One step.', cta: 'Create bucket' },
  { kind: 'sibling', label: 'Another database', detail: 'A second database in this project, with its own data and login. Next: engine and name.', cta: 'Continue' },
];

// The server refuses every new service of a project waiting to be deleted.
// A schedule is kept in the project's Postgres database.
const withSchedule = (choice: AddChoice, services: ProjectServices): AddChoice =>
  choice.kind === 'functions' && !canSchedule(services.project) ? { ...choice, detail: 'An edge function on a URL.' } : choice;

export const isScheduledForDeletion = (services: ProjectServices): boolean => services.project?.status === 'PENDING_DELETION';

// Only what this install offers and this caller may create.
export function addChoices(services: ProjectServices): AddChoice[] {
  if (isScheduledForDeletion(services)) return [];
  const offered: Record<AddKind, boolean> = {
    database: services.canAdmin && services.project?.noDatabase === true && services.project.canAddDatabase === true,
    app: services.canDevelop && services.appHosting,
    site: services.canDevelop && services.sitesOn,
    functions: services.canDevelop && services.functionsOffered,
    storage: services.canDevelop && services.storageOffered,
    sibling: services.canAdmin && services.database !== undefined && services.containerId !== undefined,
  };
  return ALL.filter((choice) => offered[choice.kind]).map((choice) => withSchedule(choice, services));
}

// The open dialog's list: what is offered, and the chosen kind even once it no longer is.
export function dialogChoices(services: ProjectServices, chosen: AddKind): AddChoice[] {
  const offered = new Set(addChoices(services).map((choice) => choice.kind));
  return ALL.filter((choice) => choice.kind === chosen || offered.has(choice.kind)).map((choice) => withSchedule(choice, services));
}

const KINDS: ReadonlySet<string> = new Set(ALL.map((choice) => choice.kind));

export interface AddState {
  readonly kind: AddKind | null;
  readonly step: 1 | 2;
}

export function parseAddState(params: URLSearchParams): AddState {
  const add = params.get('add') ?? '';
  const kind = KINDS.has(add) ? (add as AddKind) : null;
  return { kind, step: kind === 'app' && params.get('step') === '2' ? 2 : 1 };
}

export function addSearch(params: URLSearchParams, kind: AddKind | null, step: 1 | 2): URLSearchParams {
  const next = new URLSearchParams(params);
  next.delete('add');
  next.delete('step');
  if (kind) next.set('add', kind);
  if (kind && step === 2) next.set('step', '2');
  return next;
}

// A site, functions and another database have their own create pages; the dialog hands over to them.
export function continueRoute(kind: AddKind, projectId: string, containerId?: string): string | null {
  if (kind === 'sibling') return containerId ? `/projects/${containerId}?add=database` : null;
  const base = `/project/${projectId}`;
  if (kind === 'site') return `${base}/sites/new`;
  if (kind === 'functions') return `${base}/edge-functions`;
  return null;
}

export interface Unavailable {
  readonly testId: string;
  readonly text: string;
}

// Why an old create link cannot open its dialog; null when it can.
export function unavailableReason(kind: AddKind, services: ProjectServices): Unavailable | null {
  if (addChoices(services).some((choice) => choice.kind === kind)) return null;
  if (isScheduledForDeletion(services)) {
    return { testId: 'add-service-leaving', text: 'This project is scheduled for deletion, so nothing can be added to it. Cancel the deletion first.' };
  }
  if (kind === 'database' && isAddingDatabase(services.project)) {
    return { testId: 'add-database-being-added', text: 'A database is already being added to this project.' };
  }
  if (kind === 'database') {
    return services.project?.noDatabase === true
      ? { testId: 'add-database-not-allowed', text: 'This project has no database. Only an org admin or owner can add one.' }
      : { testId: 'add-database-has-one', text: 'This project already has a database.' };
  }
  if (kind === 'sibling') return { testId: 'add-another-database-not-offered', text: 'Only an org admin or owner can add another database.' };
  const installed = { app: services.appHosting, site: services.sitesOn, functions: services.functionsOffered, storage: services.storageOffered };
  if (installed[kind] && !services.canDevelop) return { testId: 'add-service-not-allowed', text: 'Adding a service needs the Developer role or above on this project.' };
  if (kind === 'app') return { testId: 'containers-unavailable', text: 'Containers are not available here. An administrator can turn app hosting on.' };
  return { testId: 'add-service-unavailable', text: 'That service is not available here.' };
}
