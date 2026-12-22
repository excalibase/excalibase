import type { ReactNode } from 'react';
import { type Rung } from '../../hooks/useProjectRole';
import { useProjectGate } from '../../hooks/useProjectGate';

interface Props {
  readonly projectId: string;
  readonly need: Rung;
  // The action in lower case, for the one-line reason: "pausing the project".
  readonly what: string;
}

// The one line saying why the controls of a page or card are off; nothing when they are on.
export function RoleReason({ projectId, need, what }: Props) {
  const { reason } = useProjectGate(projectId, need, what);
  return reason ? <p data-testid="role-reason" className="text-xs text-text-tertiary">{reason}</p> : null;
}

// Turns off every button and field inside it for a caller below the rung. It says why, unless `quiet` leaves that
// to a RoleReason elsewhere on the page. Links are not form controls: a link that starts a write has to be hidden
// by its owner (useProjectGate).
export function RoleGate({ projectId, need, what, children, quiet = false, className = 'contents' }:
  Props & { readonly children: ReactNode; readonly quiet?: boolean; readonly className?: string }) {
  const { allowed } = useProjectGate(projectId, need, what);
  return (
    <>
      {!quiet && <RoleReason projectId={projectId} need={need} what={what} />}
      <fieldset disabled={!allowed} className={className}>{children}</fieldset>
    </>
  );
}
