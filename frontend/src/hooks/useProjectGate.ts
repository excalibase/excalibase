import { serverErrorStatus } from '../utils/serverError';
import { holds, roleReason, useProjectRole, type Rung } from './useProjectRole';

// The one rule every write control in Studio follows: on only when the caller's role reaches the rung.
export function useProjectGate(projectId: string, need: Rung, what: string): { allowed: boolean; reason: string | null } {
  const state = useProjectRole(projectId);
  return { allowed: !state.failed && holds(state.role, need), reason: roleReason(state, what, need) };
}

// Whether a read is worth asking for: not while the role is loading, and not for a role known to be below the rung.
// A role that could not be read still asks, and the server decides.
export function useProjectRead(projectId: string, need: Rung): { ask: boolean; blocked: boolean } {
  const { role, isLoading, failed } = useProjectRole(projectId);
  const blocked = !isLoading && !failed && role !== null && !holds(role, need);
  return { ask: !isLoading && !blocked, blocked };
}

// For a read the server decides: access given for this one project is not in the role Studio knows, so the card always
// asks. True when the server refused it and the role says why, or is still loading; any other failure stays an error.
export function useRefusedByRole(projectId: string, error: unknown): boolean {
  const { ask } = useProjectRead(projectId, 'developer');
  return !ask && serverErrorStatus(error) === 403;
}
