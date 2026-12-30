import { useQuery } from '@tanstack/react-query';
import { api } from '../api/client';
import { listMyOrgs } from '../api/orgs';
import { useAuthStore } from '../stores/auth-store';
import type { DatabaseInstance } from '../types';

// The caller's org role on a project, as the control plane's
// RequireProjectRole reads it: the membership role in the project's org
// (Owner ⊇ Admin ⊇ Developer ⊇ Viewer), everything for a platform admin.
// Only hides controls; the server enforces the same rule on every call.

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

  if (platformAdmin) return { role: 'owner', canDevelop: true, canAdmin: true, isLoading: false, failed: false };

  const orgId = project.data?.orgId;
  const role = orgs.data?.find((org) => org.id === orgId)?.role ?? null;
  const rank = role ? (RANK[role] ?? 0) : 0;
  return {
    role,
    canDevelop: rank >= RANK.developer,
    canAdmin: rank >= RANK.admin,
    isLoading: project.isLoading || orgs.isLoading,
    failed: project.isError || orgs.isError,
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
