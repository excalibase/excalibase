import { useState } from 'react';
import type { ProjectServices } from '../useProjectServices';
import { addChoices, type AddKind } from './addModel';

// The kind whose dialog is open. It has to be offered to open, and then stays open until the address drops it:
// making the first database takes "database" off the offer while the dialog still holds its one-time password.
export function useOpenAddKind(asked: AddKind | null, services: ProjectServices): AddKind | null {
  const [opened, setOpened] = useState<AddKind | null>(null);
  const offered = asked !== null && addChoices(services).some((choice) => choice.kind === asked);
  const open = offered || (asked !== null && opened === asked) ? asked : null;
  if (opened !== open) setOpened(open);
  return open;
}
