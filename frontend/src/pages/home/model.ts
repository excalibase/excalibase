import type { DatabaseInstance } from '../../types';
import { parseInstant } from '../../utils/instant';
import { backupsPath, isRestoreInterrupted, restoreInterruptedSentence } from '../../utils/restoreState';
import { isAddingDatabase } from '../../utils/engine';
import { hasDeletionBegun, isScheduledForDeletion } from '../../utils/deletionState';
import { pauseReasonWords, stoppedPartWay } from '../../utils/pausedSentence';

// What Home and the Projects list work out from the data the Studio already loads.
// Nothing here is estimated: a number that cannot be known is left out by the caller.

const DAY_MS = 86_400_000;
const EXPIRING_SOON_DAYS = 14;
const SECURITY_WINDOW_DAYS = 60;

export interface TokenInfo {
  id: string;
  name: string;
  projectId?: string;
  expiresAt?: string | null;
}

export interface AppInfo {
  projectId: string;
  appId: string;
  name: string;
  status: string;
}

export interface AttentionAction {
  label: string;
  to?: string;
  resumeProjectId?: string;
}

export type AttentionKind = 'project-failed' | 'app-failed' | 'project-leaving' | 'token-expired' | 'project-paused' | 'token-expiring';

export interface AttentionItem {
  id: string;
  kind: AttentionKind;
  before: string;
  subject: string;
  after: string;
  actions: AttentionAction[];
}

const KIND_ORDER: AttentionKind[] = ['project-failed', 'app-failed', 'project-leaving', 'token-expired', 'project-paused', 'token-expiring'];

const nameOf = (project: Pick<DatabaseInstance, 'projectId' | 'projectName'>): string => project.projectName?.trim() || project.projectId;

const settingsPath = (projectId: string): string => `/project/${projectId}/settings`;

function formatDate(value: string | number): string {
  const at = new Date(parseInstant(value));
  if (Number.isNaN(at.getTime())) return 'unknown';
  return at.toLocaleDateString(undefined, { year: 'numeric', month: 'short', day: 'numeric' });
}

function expiryOf(token: TokenInfo): number | null {
  if (!token.expiresAt) return null;
  const time = parseInstant(token.expiresAt);
  return Number.isNaN(time) ? null : time;
}

const isFailed = (project: DatabaseInstance): boolean =>
  project.status === 'FAILED' || (project.currentStage === 'FAILED' && (!project.status || project.status === 'PROVISIONING'));

function tokenItem(token: TokenInfo, kind: 'token-expired' | 'token-expiring', expiry: number): AttentionItem {
  const reach = token.projectId ? '' : ' It can reach all your projects.';
  return {
    id: `${kind}:${token.id}`,
    kind,
    before: 'Key ',
    subject: token.name,
    after: kind === 'token-expired' ? ` expired on ${formatDate(expiry)}.${reach}` : ` expires on ${formatDate(expiry)}.${reach}`,
    actions: [{ label: kind === 'token-expired' ? 'Revoke' : 'Review', to: '/account/tokens' }],
  };
}

const resumeAndDelete = (project: DatabaseInstance, mayDelete: boolean): AttentionItem['actions'] => [
  { label: 'Resume', resumeProjectId: project.projectId },
  ...(mayDelete ? [{ label: 'Delete', to: settingsPath(project.projectId) }] : []),
];

function stoppedItem(project: DatabaseInstance, said: string, mayDelete: boolean): AttentionItem {
  return { id: `project-paused:${project.projectId}`, kind: 'project-paused', before: '', subject: nameOf(project), after: `: ${said}`, actions: resumeAndDelete(project, mayDelete) };
}

function pausedItem(project: DatabaseInstance, mayDelete: boolean): AttentionItem {
  const reason = pauseReasonWords(project.pauseReason);
  const since = project.lastActiveAt ?? project.updatedAt;
  const pausedSince = since ? ` since ${formatDate(since)}` : '';
  const pausedReason = reason ? ` (${reason})` : '';
  return {
    id: `project-paused:${project.projectId}`,
    kind: 'project-paused',
    before: '',
    subject: nameOf(project),
    after: ` has been paused${pausedSince}${pausedReason}.`,
    actions: resumeAndDelete(project, mayDelete),
  };
}

// Only an Owner can cancel a deletion; the button is in the project's settings.
function leavingItem(project: DatabaseInstance, now: Date, mayCancelDeletion: boolean): AttentionItem {
  const due = parseInstant(project.deletionDueAt);
  const until = Number.isNaN(due) ? ' is scheduled for deletion. Until it starts' : ` is scheduled for deletion on ${formatDate(due)}. Until then`;
  const when = due <= now.getTime() ? ' is due for deletion. Until it starts' : until;
  return {
    id: `project-leaving:${project.projectId}`,
    kind: 'project-leaving',
    before: '',
    subject: nameOf(project),
    after: `${when} an Owner can bring it back.`,
    actions: [mayCancelDeletion ? { label: 'Cancel deletion', to: settingsPath(project.projectId) } : { label: 'Open', to: `/project/${project.projectId}` }],
  };
}

export function attentionItems(input: { projects: readonly DatabaseInstance[]; tokens: readonly TokenInfo[]; apps: readonly AppInfo[]; now: Date; mayDelete?: boolean; mayCancelDeletion?: boolean }): AttentionItem[] {
  const { projects, tokens, apps, now, mayDelete = true, mayCancelDeletion = true } = input;
  const items: AttentionItem[] = [];
  for (const project of projects) {
    if (hasDeletionBegun(project)) continue;
    if (isScheduledForDeletion(project)) {
      items.push(leavingItem(project, now, mayCancelDeletion));
    } else if (isRestoreInterrupted(project)) {
      items.push({ id: `project-failed:${project.projectId}`, kind: 'project-failed', before: '', subject: nameOf(project), after: `: ${restoreInterruptedSentence(project)}`, actions: [{ label: 'Open Backups', to: backupsPath(project.projectId) }] });
    } else if (isFailed(project)) {
      items.push({ id: `project-failed:${project.projectId}`, kind: 'project-failed', before: '', subject: nameOf(project), after: ' did not finish building.', actions: [{ label: 'See why', to: `/project/${project.projectId}` }] });
    } else if (project.databaseState === 'DOWN') {
      items.push({ id: `project-failed:${project.projectId}`, kind: 'project-failed', before: '', subject: nameOf(project), after: ' has a database that is down.', actions: [{ label: 'Open', to: `/project/${project.projectId}` }] });
    } else if (project.status === 'PAUSED') {
      items.push(pausedItem(project, mayDelete));
    } else {
      const said = stoppedPartWay(project);
      if (said) items.push(stoppedItem(project, said, mayDelete));
    }
  }
  for (const app of apps) {
    if (app.status === 'FAILED') {
      items.push({ id: `app-failed:${app.projectId}:${app.appId}`, kind: 'app-failed', before: 'App ', subject: app.name, after: ' is failing.', actions: [{ label: 'Open', to: `/project/${app.projectId}/containers/${app.appId}` }] });
    }
  }
  for (const token of tokens) {
    const expiry = expiryOf(token);
    if (expiry === null) continue;
    if (expiry <= now.getTime()) items.push(tokenItem(token, 'token-expired', expiry));
    else if (expiry - now.getTime() <= EXPIRING_SOON_DAYS * DAY_MS) items.push(tokenItem(token, 'token-expiring', expiry));
  }
  return items.sort((a, b) => KIND_ORDER.indexOf(a.kind) - KIND_ORDER.indexOf(b.kind));
}

export interface HealthCounts { running: number; paused: number; failing: number; inProgress: number; unknown?: number; noDatabase?: number }

// `serving` holds the projects with a running app or a live site: what a project with no database runs (EXC-1267).
export function healthCounts(projects: readonly DatabaseInstance[], serving: ReadonlySet<string> = new Set()): HealthCounts {
  const counts: HealthCounts = { running: 0, paused: 0, failing: 0, inProgress: 0 };
  for (const project of projects) {
    if (isScheduledForDeletion(project) || hasDeletionBegun(project)) continue;
    if (isFailed(project) || isRestoreInterrupted(project) || project.databaseState === 'DOWN') counts.failing++;
    else if (project.databaseState === 'UNKNOWN') counts.unknown = (counts.unknown ?? 0) + 1;
    else if (project.status === 'ACTIVE' && project.noDatabase === true && !serving.has(project.projectId)) counts.noDatabase = (counts.noDatabase ?? 0) + 1;
    else if (project.status === 'ACTIVE') counts.running++;
    else if (project.status === 'PAUSED') counts.paused++;
    else counts.inProgress++;
  }
  return counts;
}

export interface SecuritySummary { openDatabases: number; allProjectTokens: number; expiringTokens: number }

export function securitySummary(input: { tokens: readonly TokenInfo[]; openDatabases: number; now: Date }): SecuritySummary {
  const live = input.tokens.filter((token) => {
    const expiry = expiryOf(token);
    return expiry === null || expiry > input.now.getTime();
  });
  return {
    openDatabases: input.openDatabases,
    allProjectTokens: live.filter((token) => !token.projectId).length,
    expiringTokens: live.filter((token) => {
      const expiry = expiryOf(token);
      return expiry !== null && expiry - input.now.getTime() <= SECURITY_WINDOW_DAYS * DAY_MS;
    }).length,
  };
}

// The Projects list.

// null: not loaded (yet) or not readable, which is not the same as none.
// `failed` names a list that could not be read, which is not the same as none.
export interface ProjectServices { apps: number | null; sites: number | null; failed?: readonly ('apps' | 'sites')[] }

export function servicesOf(apps: readonly unknown[] | undefined, sites: readonly unknown[] | undefined, failed: readonly ('apps' | 'sites')[] = []): ProjectServices {
  return { apps: apps ? apps.length : null, sites: sites ? sites.length : null, failed };
}

function databaseLabel(project: DatabaseInstance): string | null {
  if (isAddingDatabase(project)) return 'Database being added';
  if (project.noDatabase === true) return null;
  if (project.documentDb === true) return 'DocumentDB';
  if (project.databaseType === 'MYSQL') return ['MySQL', project.mysqlVersion].filter(Boolean).join(' ');
  if (project.databaseType === 'POSTGRESQL') return ['Postgres', project.postgresVersion].filter(Boolean).join(' ');
  return String(project.databaseType);
}

const count = (n: number, noun: string) => `${n} ${noun}${n === 1 ? '' : 's'}`;

export function containsLabel(project: DatabaseInstance, services: ProjectServices): string {
  const parts: string[] = [];
  const database = databaseLabel(project);
  if (database) parts.push(database);
  if (services.apps) parts.push(count(services.apps, 'app'));
  if (services.sites) parts.push(count(services.sites, 'site'));
  for (const list of services.failed ?? []) parts.push(`${list} unavailable`);
  if (parts.length > 0) return parts.join(' + ');
  return services.apps === null || services.sites === null ? '…' : 'Empty project';
}

export type StatusKey = 'running' | 'paused' | 'empty' | 'failed' | 'working' | 'deleting';
export type Tone = 'green' | 'amber' | 'red' | 'blue' | 'neutral';
export interface ProjectStatus { key: StatusKey; label: string; tone: Tone }

const WORKING_LABEL: Record<string, string> = { PAUSING: 'Pausing', RESUMING: 'Resuming', UPGRADING: 'Upgrading', RESTORING: 'Restoring', PROVISIONING: 'Setting up' };

export function projectStatus(project: DatabaseInstance, services: ProjectServices): ProjectStatus {
  if (isScheduledForDeletion(project)) {
    const due = parseInstant(project.deletionDueAt);
    return { key: 'deleting', label: Number.isNaN(due) ? 'Scheduled for deletion' : `Scheduled for deletion · ${formatDate(due)}`, tone: 'red' };
  }
  if (hasDeletionBegun(project)) return { key: 'deleting', label: 'Deleting', tone: 'red' };
  if (isFailed(project)) return { key: 'failed', label: 'Failed', tone: 'red' };
  if (isRestoreInterrupted(project)) return { key: 'failed', label: 'Restore interrupted', tone: 'red' };
  if (project.status === 'PAUSED') {
    const reason = pauseReasonWords(project.pauseReason);
    return { key: 'paused', label: reason ? `Paused · ${reason}` : 'Paused', tone: 'amber' };
  }
  if (project.databaseState === 'DOWN') return { key: 'failed', label: 'Down', tone: 'red' };
  if (project.databaseState === 'UNKNOWN') return { key: 'working', label: 'Unknown', tone: 'neutral' };
  if (project.status === 'ACTIVE') {
    const empty = project.noDatabase === true && services.apps === 0 && services.sites === 0;
    return empty ? { key: 'empty', label: 'No services yet', tone: 'neutral' } : { key: 'running', label: 'Running', tone: 'green' };
  }
  return { key: 'working', label: WORKING_LABEL[project.status] ?? 'In progress', tone: 'blue' };
}

export function rowAction(project: DatabaseInstance, status: ProjectStatus): AttentionAction {
  const to = `/project/${project.projectId}`;
  if (isScheduledForDeletion(project)) return { label: 'Cancel deletion', to: settingsPath(project.projectId) };
  if (isRestoreInterrupted(project)) return { label: 'Backups', to: backupsPath(project.projectId) };
  if (status.key === 'paused' || stoppedPartWay(project)) return { label: 'Resume', resumeProjectId: project.projectId };
  if (status.key === 'empty') return { label: 'Add service', to };
  return { label: 'Open', to };
}

export function lastUsedAt(project: DatabaseInstance): number | null {
  const time = parseInstant(project.lastSeenAt ?? project.lastActiveAt);
  return Number.isNaN(time) ? null : time;
}

const RELATIVE = new Intl.RelativeTimeFormat('en', { numeric: 'always' });
const UNITS: [Intl.RelativeTimeFormatUnit, number][] = [['year', 365 * DAY_MS], ['month', 30 * DAY_MS], ['day', DAY_MS], ['hour', 3_600_000], ['minute', 60_000]];

export function relativeTime(value: string | number, now: Date): string {
  const time = parseInstant(value);
  if (Number.isNaN(time)) return '';
  const elapsed = now.getTime() - time;
  for (const [unit, size] of UNITS) {
    if (elapsed >= size) return RELATIVE.format(-Math.floor(elapsed / size), unit);
  }
  return 'just now';
}
