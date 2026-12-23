import { useProjectRole } from '../../hooks/useProjectRole';
import { useProjectRead } from '../../hooks/useProjectGate';

interface Props {
  readonly projectId: string;
  // What the page leaves out below each rung, as the start of a sentence: "Connection details".
  readonly admin?: string;
  readonly developer?: string;
}

// Says once, for a whole page, which parts are left out for the caller's role. Nothing when none are.
export function RoleHidden({ projectId, admin, developer }: Props) {
  const { role } = useProjectRole(projectId);
  const adminBlocked = useProjectRead(projectId, 'admin').blocked;
  const developerBlocked = useProjectRead(projectId, 'developer').blocked;
  const sentences = [
    admin && adminBlocked ? `${admin} need the Admin role or above.` : null,
    developer && developerBlocked ? `${developer} need the Developer role or above.` : null,
  ].filter(Boolean);
  if (!role || sentences.length === 0) return null;
  const held = `${role.charAt(0).toUpperCase()}${role.slice(1)}`;
  return (
    <p data-testid="role-hidden" className="rounded-lg border border-border-primary bg-bg-secondary px-4 py-3 text-sm text-text-secondary">
      You are {/^[AEIOU]/.test(held) ? 'an' : 'a'} {held} on this project. {sentences.join(' ')}
    </p>
  );
}
