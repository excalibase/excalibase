import { ErrorState } from '../ui/v2/ErrorState';
import { serverErrorMessage } from '../../utils/serverError';

// What a failed read says besides the server's reason: reading changed nothing.
const READ_CHANGED_NOTHING = 'Nothing was changed; try again in a moment.';

interface Props {
  // What could not be read, e.g. "The overview".
  readonly what: string;
  readonly error: unknown;
  readonly onRetry: () => void;
}

// The States board's error for the admin console: what happened, the server's own reason, that nothing changed, Try again.
export function AdminReadFailed({ what, error, onRetry }: Props) {
  const reason = serverErrorMessage(error, 'The server did not say why');
  const sentence = /[.!?]$/.test(reason) ? reason : `${reason}.`;
  return (
    <ErrorState title={`${what} could not be loaded`} onRetry={onRetry}>
      {sentence} {READ_CHANGED_NOTHING}
    </ErrorState>
  );
}
