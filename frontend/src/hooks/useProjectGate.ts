import { holds, roleReason, useProjectRole, type Rung } from './useProjectRole';

// The one rule every write control in Studio follows: on only when the caller's role reaches the rung.
export function useProjectGate(projectId: string, need: Rung, what: string): { allowed: boolean; reason: string | null } {
  const state = useProjectRole(projectId);
  return { allowed: !state.failed && holds(state.role, need), reason: roleReason(state, what, need) };
}
