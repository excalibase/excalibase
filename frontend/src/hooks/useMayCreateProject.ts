import { useAuthStore } from '../stores/auth-store';
import { useOrgAccess } from './useOrgAccess';

// Whether to offer "New project" for the org in the top bar, by the same answer the organization page reads.
// With no org at all it is offered: the new project page says what to do then.
export function useMayCreateProject(orgId: string | undefined, orgsLoading: boolean): boolean {
  const platformAdmin = useAuthStore((s) => s.user?.role === 'platform_admin');
  const { can } = useOrgAccess(orgId);
  if (orgsLoading) return false;
  return !orgId || platformAdmin || can('project:Create');
}
