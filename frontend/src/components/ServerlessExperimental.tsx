import { Badge } from './ui/v2/Badge';

export const SERVERLESS_EXPERIMENTAL_NOTE =
  'Experimental: a sleeping database takes a few seconds to wake. Available for single-copy Postgres only.';

// The Experimental badge and its one line, shown wherever a user meets the serverless choice.
export function ServerlessExperimental() {
  return (
    <div className="mt-1 flex flex-wrap items-center gap-2">
      <span data-testid="serverless-experimental-badge">
        <Badge tone="warn">Experimental</Badge>
      </span>
      <span className="text-text-tertiary" data-testid="serverless-experimental-note">
        {SERVERLESS_EXPERIMENTAL_NOTE}
      </span>
    </div>
  );
}
