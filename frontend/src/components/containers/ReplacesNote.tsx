import { isDeployInProgress, type Deploy } from '../../api/apps';

// What a new deploy does to the one that runs, said before the click.
export function ReplacesNote({ current }: { readonly current?: Deploy }) {
  if (!current || !isDeployInProgress(current.status)) return null;
  return (
    <p className="text-sm text-text-secondary" data-testid="replaces-note">
      Revision {current.revision} is still being deployed. If you deploy now, a new deploy with the settings as they are
      saved replaces it.
    </p>
  );
}
