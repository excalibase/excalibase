import { apiErrorMessage } from '../../api/apps';
import { ErrorState } from '../ui/v2/ErrorState';

// What a failed read says besides the server's reason: reading changed nothing.
export const READ_CHANGED_NOTHING = 'Nothing was changed; try again in a moment.';

interface Props {
  // What could not be read, e.g. "The containers".
  readonly what: string;
  readonly error: unknown;
  readonly onRetry: () => void;
}

// The States board's error: what happened (the server's own reason), that reading changed nothing, and Try again.
export function ReadFailed({ what, error, onRetry }: Props) {
  return (
    <ErrorState title={`${what} could not be loaded`} onRetry={onRetry}>
      {apiErrorMessage(error, READ_CHANGED_NOTHING)}
    </ErrorState>
  );
}
