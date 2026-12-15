import { cloneElement, isValidElement, type ReactElement, type ReactNode } from 'react';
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

// A label tied to its control by id; the hint or the error describes the control, and an error also marks it invalid and is announced.
export function Field({ id, label, note, hint, error, className = '', errorTestId, children }: Props) {
  const noteId = error ? `${id}-error` : `${id}-hint`;
  const described = error || hint ? noteId : undefined;
  const control = isValidElement(children)
    ? cloneElement(children as ReactElement<Record<string, unknown>>, { 'aria-describedby': described, ...(error ? { 'aria-invalid': true } : {}) })
    : children;
  return (
    <div className={`${FIELD} ${className}`}>
      <label htmlFor={id}>{label}{note && <span className="ml-1.5 text-text-tertiary">{note}</span>}</label>
      {control}
      {error ? <span id={noteId} role="alert" className={FIELD_ERROR} data-testid={errorTestId}>{error}</span> : hint && <span id={noteId} className={HINT}>{hint}</span>}
    </div>
  );
}
