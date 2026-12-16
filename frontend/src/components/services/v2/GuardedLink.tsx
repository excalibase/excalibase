import { Link, type LinkProps } from 'react-router-dom';
import { mayLeave } from '../../../stores/held-secret';

// A link that asks first while a one-time secret is on screen, so it does not vanish silently.
export function GuardedLink({ onClick, ...rest }: LinkProps) {
  return (
    <Link
      {...rest}
      onClick={(event) => {
        if (!mayLeave()) event.preventDefault();
        else onClick?.(event);
      }}
    />
  );
}
