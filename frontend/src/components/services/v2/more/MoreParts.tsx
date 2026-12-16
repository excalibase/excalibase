import { useEffect, useRef, type ReactNode } from 'react';
import { ConfirmModal } from '../../../ui/ConfirmModal';
import { ErrorState } from '../../../ui/v2/ErrorState';
import { Skeleton } from '../../../ui/Skeleton';
import { serverErrorMessage } from '../../../../utils/serverError';

export const formCard = 'space-y-3 rounded-lg border border-border-primary bg-bg-secondary p-4';
export const linkButton = 'text-purple-400 hover:underline';
export const dangerLink = 'text-bad-text hover:underline';
export const mono = 'font-mono text-xs text-text-secondary';

// The title of a view with its one-line purpose and the action that belongs to it.
export function ViewHead({ title, description, action }: { readonly title: string; readonly description: string; readonly action?: ReactNode }) {
  return (
    <div className="mb-3 flex flex-wrap items-start justify-between gap-3">
      <div className="min-w-0">
        <h3 className="text-sm font-semibold text-text-primary">{title}</h3>
        <p className="text-xs text-text-tertiary">{description}</p>
      </div>
      {action}
    </div>
  );
}

// Empty: says what is missing and why it is fine, never a blank box.
export function EmptyView({ title, children, testId }: { readonly title: string; readonly children?: ReactNode; readonly testId?: string }) {
  return (
    <div data-testid={testId} className="rounded-lg border border-border-primary bg-bg-secondary px-4 py-8 text-center">
      <p className="text-sm font-semibold text-text-primary">{title}</p>
      {children && <p className="mx-auto mt-1 max-w-md text-xs text-text-tertiary">{children}</p>}
    </div>
  );
}

// Error: what happened, then the server's reason; the list is never shown as empty after a failed read.
export function LoadFailed({ what, error, onRetry }: { readonly what: string; readonly error: unknown; readonly onRetry: () => void }) {
  return (
    <ErrorState title={`The ${what} could not be loaded`} onRetry={onRetry}>
      {serverErrorMessage(error, 'The server did not say why. Your data is not changed.')}
    </ErrorState>
  );
}

// Loading: skeletons that hold the layout still.
export function ListLoading() {
  return (
    <div className="space-y-2" aria-busy="true" data-testid="more-loading">
      <Skeleton className="h-6 w-1/3" />
      <Skeleton className="h-10 w-full" />
      <Skeleton className="h-10 w-full" />
    </div>
  );
}

// A failed action stays on the screen next to the control that started it, as well as in the toast.
export function ActionError({ error, fallback }: { readonly error: unknown; readonly fallback: string }) {
  if (error == null) return null;
  return <p role="alert" className="break-words text-xs text-bad-text">{serverErrorMessage(error, fallback)}</p>;
}

export function Field({ id, label, hint, children }: { readonly id: string; readonly label: string; readonly hint?: string; readonly children: ReactNode }) {
  return (
    <div className="min-w-0">
      <label htmlFor={id} className="mb-1 block text-xs text-text-secondary">{label}</label>
      {children}
      {hint && <p className="mt-1 text-xs text-text-tertiary">{hint}</p>}
    </div>
  );
}

// Two quick clicks both land before a render: one request at a time.
export function useSingleFlight() {
  const busy = useRef(false);
  return (start: (done: () => void) => void) => {
    if (busy.current) return;
    busy.current = true;
    start(() => { busy.current = false; });
  };
}

interface DropConfirmProps {
  readonly open: boolean;
  readonly title: string;
  readonly message: string;
  readonly confirmLabel: string;
  readonly confirmText?: string;
  readonly pending: boolean;
  readonly error: unknown;
  // Clears the failed request, so the next target never opens under the last one's error.
  readonly reset: () => void;
  readonly onConfirm: () => void;
  readonly onClose: () => void;
}

// The confirm of the States board: names what goes, shows the reason if it fails, closes only when it worked.
export function DropConfirm({ open, title, message, confirmLabel, confirmText, pending, error, reset, onConfirm, onClose }: DropConfirmProps) {
  const clear = useRef(reset);
  useEffect(() => { clear.current = reset; });
  // Opening or closing the dialog starts clean.
  useEffect(() => { clear.current(); }, [open]);
  return (
    <ConfirmModal open={open} onClose={onClose} onConfirm={onConfirm} title={title} message={message} confirmLabel={confirmLabel} confirmText={confirmText} destructive loading={pending}>
      <ActionError error={error} fallback="The server refused" />
    </ConfirmModal>
  );
}
