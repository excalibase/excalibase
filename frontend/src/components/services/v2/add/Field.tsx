import type { ReactNode } from 'react';
import { FIELD, FIELD_ERROR, HINT } from './fieldStyles';

interface Props {
  readonly id: string;
  readonly label: string;
  readonly note?: string;
  readonly hint?: string;
  readonly error?: string;
  readonly className?: string;
  readonly errorTestId?: string;
  readonly children: ReactNode;
}

// A label tied to its control by id, so the hint and the error are not part of its name.
export function Field({ id, label, note, hint, error, className = '', errorTestId, children }: Props) {
  return (
    <div className={`${FIELD} ${className}`}>
      <label htmlFor={id}>{label}{note && <span className="ml-1.5 text-text-tertiary">{note}</span>}</label>
      {children}
      {error ? <span className={FIELD_ERROR} data-testid={errorTestId}>{error}</span> : hint && <span className={HINT}>{hint}</span>}
    </div>
  );
}
