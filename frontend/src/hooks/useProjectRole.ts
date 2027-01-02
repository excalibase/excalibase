import { useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from '../api/client';
import { listMyOrgs } from '../api/orgs';
import { useAuthStore } from '../stores/auth-store';
import { serverErrorStatus } from '../utils/serverError';
import type { DatabaseInstance } from '../types';

// What the caller may do on a project: their role in its org (Owner ⊇ Admin ⊇ Developer ⊇ Viewer), or what the server
// says for this one project where that is more, since access can be given for a single project (EXC-1562). Everything
// for a platform admin. This is the one place in Studio that reads a role's name for a project; it only hides
// controls, and the server enforces its own rule on every call.

const RANK: Record<string, number> = { viewer: 1, developer: 2, admin: 3, owner: 4 };

// The lowest role a write needs, the same rung the server's route asks for.
export type Rung = 'viewer' | 'developer' | 'admin' | 'owner';
const RUNG_NAME: Record<Rung, string> = { viewer: 'Viewer', developer: 'Developer', admin: 'Admin', owner: 'Owner' };

export interface ProjectRole {
  role: string | null;
  canDevelop: boolean;
  canAdmin: boolean;
  isLoading: boolean;
  // The role could not be read (the project or the organizations failed to load); nothing is granted.
  failed: boolean;
}

// The server's answer for this caller on this project (ProjectRightsHandler): canDelete is what a Developer may,
// canAdminister what an Admin may, by role or by policy.
interface ProjectRights {
  canDelete?: boolean;
  canAdminister?: boolean;
}

async function readRights(projectId: string, known: ProjectRights | undefined): Promise<ProjectRights> {
  try {
    return (await api.get<ProjectRights>(`/projects/${projectId}/access/`)).data ?? {};
  } catch (error) {
    const status = serverErrorStatus(error) ?? 0;
    const refused = status >= 400 && status < 500 && status !== 408 && status !== 429;
    return refused ? {} : known ?? {};
  }
}

function withRights(role: string | null, rights: ProjectRights | undefined): string | null {
  const given = rights?.canAdminister ? 'admin' : rights?.canDelete ? 'developer' : null;
  return given && !holds(role, given) ? given : role;
}

// A project being deleted or restored answers 409, and a failed read says nothing: then the org role alone counts. Such a
// read is an empty answer and not an error: an error is asked again by every part that opens, and the page would
// fall back to loading each time. A later read that fails without a refusal keeps what the server said before. The
// answer is kept for each person: whoever signs in next on the same tab is never offered the rights of the one before.
function useProjectRights(projectId: string, enabled: boolean) {
  const client = useQueryClient();
  const userId = useAuthStore((s) => s.user?.id);
  const queryKey = ['project-rights', projectId, userId];
  return useQuery({
    queryKey,
    queryFn: () => readRights(projectId, client.getQueryData<ProjectRights>(queryKey)),
    enabled,
    staleTime: 30_000,
  });
}

// The same for a project container, whose page knows its org: whether the caller may add a database to it.
export function useContainerAdmin(containerId: string, orgRole: string | null): { allowed: boolean; isLoading: boolean } {
  const byRole = holds(orgRole, 'admin');
  const rights = useProjectRights(containerId, containerId !== '' && !byRole);
  return { allowed: byRole || rights.data?.canAdminister === true, isLoading: !byRole && rights.isLoading };
}

export function useProjectRole(projectId: string): ProjectRole {
  const platformAdmin = useAuthStore((s) => s.user?.role === 'platform_admin');
  const project = useQuery({
    queryKey: ['instance', projectId],
    queryFn: async () => (await api.get<DatabaseInstance>(`/provision/${projectId}`)).data,
    enabled: !!projectId && !platformAdmin,
    staleTime: 30_000,
  });
  const orgs = useQuery({
    queryKey: ['my-orgs'],
    queryFn: listMyOrgs,
    enabled: !platformAdmin,
    staleTime: 60_000,
  });

  const orgRole = orgs.data?.find((org) => org.id === project.data?.orgId)?.role ?? null;
  const loading = project.isLoading || orgs.isLoading;
  const failed = project.isError || orgs.isError;
  // Asked beside the role, not after it, so nobody waits longer than for the slowest of the three; an org Admin waits for none of it.
  const rights = useProjectRights(projectId, !!projectId && !platformAdmin);

  if (platformAdmin) return { role: 'owner', canDevelop: true, canAdmin: true, isLoading: false, failed: false };

  const role = withRights(orgRole, rights.data);
  return {
    role,
    canDevelop: holds(role, 'developer'),
    canAdmin: holds(role, 'admin'),
    isLoading: loading || (!holds(orgRole, 'admin') && rights.isLoading),
    failed,
  };
}

// Why a write is off for this caller, or null when it is on (or the role is still loading, which shows nothing so
// nothing flashes on and then off). `what` is the action in lower case, such as "running SQL" or "changing data".
// A role that could not be read turns writes off too. The server refuses the same writes.
export function roleReason(state: Pick<ProjectRole, 'isLoading' | 'failed' | 'role'>, what: string, need: Rung = 'developer'): string | null {
  const { isLoading, failed, role } = state;
  if (isLoading || holds(role, need)) return null;
  if (failed) return `We couldn't load your role on this project, so ${what} is turned off. Reload the page to try again.`;
  const needed = need === 'owner' ? 'the Owner role' : `the ${RUNG_NAME[need]} role or above`;
  const sentence = `${what.charAt(0).toUpperCase()}${what.slice(1)} needs ${needed}.`;
  const held = Object.hasOwn(RANK, role ?? '') ? `${role!.charAt(0).toUpperCase()}${role!.slice(1)}` : null;
  if (held) return `You are ${/^[AEIOU]/.test(held) ? 'an' : 'a'} ${held} on this project. ${sentence}`;
  return `Your role on this project does not allow ${what}. It needs ${needed}.`;
}

export function holds(role: string | null, need: Rung): boolean {
  return (RANK[role ?? ''] ?? 0) >= RANK[need];
}
