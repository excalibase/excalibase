import { useProjectRole } from '../../hooks/useProjectRole';
import { useProjectRead } from '../../hooks/useProjectGate';

interface Props {
  readonly projectId: string;
  // What the page leaves out below each rung, as the start of a sentence: "Connection details".
  readonly admin?: string;
  readonly developer?: string;
  // The parts the server refused below Developer, where the page asks it; `served` when it answered one all the same.
  readonly refused?: { readonly parts: readonly string[]; readonly served: boolean };
}

// "The public port needs", "The public port and allowed origins need".
function partsNeed(parts: readonly string[]): string {
  const list = parts.length > 1 ? `${parts.slice(0, -1).join(', ')} and ${parts.at(-1)}` : parts[0];
  const verb = parts.length === 1 && list.startsWith('the ') ? 'needs' : 'need';
  return `${list.charAt(0).toUpperCase()}${list.slice(1)} ${verb}`;
}

// Says once, for a whole page, which parts are left out for the caller's role. Nothing when none are.
export function RoleHidden({ projectId, admin, developer, refused }: Props) {
  const { role } = useProjectRole(projectId);
  const adminBlocked = useProjectRead(projectId, 'admin').blocked;
  const developerBlocked = useProjectRead(projectId, 'developer').blocked;
  const sentences = [
    admin && adminBlocked ? `${admin} need the Admin role or above.` : null,
    developer && developerBlocked ? `${developer} need the Developer role or above.` : null,
    refused && refused.parts.length > 0 ? `${partsNeed(refused.parts)} the Developer role or above.` : null,
  ].filter(Boolean);
  if (!role || sentences.length === 0) return null;
  // A read above this role that was served: the caller has more here than Studio's role says, so the role is not named.
  const more = developerBlocked && refused?.served;
  const held = `${role.charAt(0).toUpperCase()}${role.slice(1)}`;
  return (
    <p data-testid="role-hidden" className="rounded-lg border border-border-primary bg-bg-secondary px-4 py-3 text-sm text-text-secondary">
      {!more && `You are ${/^[AEIOU]/.test(held) ? 'an' : 'a'} ${held} on this project. `}{sentences.join(' ')}
    </p>
  );
}
