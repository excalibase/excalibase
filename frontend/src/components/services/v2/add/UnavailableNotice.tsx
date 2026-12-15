import type { Unavailable } from './addModel';

// An old create link that cannot open its dialog says why, and can be dismissed.
export function UnavailableNotice({ reason, onDismiss }: { readonly reason: Unavailable; readonly onDismiss: () => void }) {
  return (
    <div role="alert" data-testid={reason.testId} className="mx-5 mt-3 flex flex-wrap items-center gap-3 rounded-lg border border-border-secondary bg-surface-card px-4 py-3 text-sm text-text-secondary">
      <span className="flex-1">{reason.text}</span>
      <button type="button" className="btn" onClick={onDismiss}>Dismiss</button>
    </div>
  );
}
