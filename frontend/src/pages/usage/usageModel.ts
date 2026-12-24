import type { TierConfig } from '../../api/tiers';
import type { DatabaseInstance } from '../../types';
import type { ContainerService, ProjectContainer } from '../../api/projectContainers';
import type { LoadedServices } from '../home/useHomeData';

// The statuses that give a project slot back; mirrors NonSlotStatuses in server-go/internal/storage/org_limit.go.
export const GONE = new Set(['PENDING_DELETION', 'DELETING', 'BACKUPS_PENDING_DELETE']);
const UNITS: Record<string, number> = { Mi: 1 / 1024, Gi: 1, Ti: 1024 };

// A Kubernetes-style quantity ("5Gi", "512Mi") in gibibytes; null when absent or not one.
export function parseGiB(quantity: string | undefined): number | null {
  const match = /^(\d+(?:\.\d+)?)(Mi|Gi|Ti)$/.exec(quantity ?? '');
  return match ? Number(match[1]) * UNITS[match[2]] : null;
}

export interface ProjectUsage { projectId: string; name: string; apps: number | null; storageGiB: number | null }

export interface OrgUsage {
  // limit null: the plan sets none, or the plan list is not loaded (see limitsKnown).
  // used null: the project list is not read yet.
  projects: { used: number | null; limit: number | null };
  databases: number;
  storageGiB: number | null;
  // True when a project with a database reported no size, so the total is a floor.
  storagePartial: boolean;
  perProject: ProjectUsage[];
  limitsKnown: boolean;
}

export interface UsageOptions {
  // Self-hosted installs are not metered: the server applies no project cap.
  selfHosted?: boolean;
  appsOn?: boolean;
  // False while the install config is unanswered: no plan is read, so no limit is claimed.
  ready?: boolean;
  // The organization's projects as GET /projects lists them; absent while unread.
  containers?: readonly ProjectContainer[];
}

// The plan counts projects, not the databases in them (orgSlotHoldersSQL). A project the server does not
// count is left out: a failed one with no app or site, and one that only holds a read replica.
function holdsSlot(services: readonly ContainerService[], replicas: ReadonlySet<string>): boolean {
  const databases = services.filter((s) => s.kind === 'database');
  if (databases.length === 0) return true;
  if (databases.every((s) => replicas.has(s.id))) return false;
  return databases.some((s) => s.status !== 'FAILED') || services.some((s) => s.kind === 'app' || s.kind === 'site');
}

function projectsInUse(containers: readonly ProjectContainer[], databases: readonly DatabaseInstance[]): number {
  const replicas = new Set(databases.filter((d) => d.kind === 'READ_REPLICA').map((d) => d.projectId));
  return containers.filter((c) => !GONE.has(c.status) && c.status !== 'DELETED' && holdsSlot(c.services, replicas)).length;
}

export function orgUsage(projects: readonly DatabaseInstance[], tier: TierConfig | undefined, services: ReadonlyMap<string, LoadedServices>, options: UsageOptions = {}): OrgUsage {
  const { appsOn = true, ready = true } = options;
  const selfHosted = ready && options.selfHosted === true;
  const plan = ready ? tier : undefined;
  // The server may enforce another count than the one saved on the plan; an older server names only the saved one.
  const cap = plan?.maxProjectsInForce ?? plan?.maxProjects ?? 0;
  const live = projects.filter((p) => !GONE.has(p.status));
  const perProject = live.map((p) => ({
    projectId: p.projectId,
    name: p.projectName || p.projectId,
    apps: appsOn ? services.get(p.projectId)?.apps?.length ?? null : null,
    storageGiB: p.noDatabase ? null : parseGiB(p.storageSize),
  }));
  const sizes = perProject.map((p) => p.storageGiB).filter((v): v is number => v !== null);
  return {
    projects: { used: options.containers ? projectsInUse(options.containers, projects) : null, limit: !selfHosted && cap > 0 ? cap : null },
    databases: live.filter((p) => p.noDatabase !== true).length,
    storageGiB: sizes.length > 0 ? sizes.reduce((a, b) => a + b, 0) : null,
    storagePartial: live.some((p) => p.noDatabase !== true && parseGiB(p.storageSize) === null),
    perProject,
    limitsKnown: selfHosted || plan !== undefined,
  };
}
