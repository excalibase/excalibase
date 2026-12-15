import type { ReactNode } from 'react';

interface ErrorStateProps {
  // What happened, in a sentence.
  readonly title: string;
  // Whether the data is safe and what to do next.
  readonly children?: ReactNode;
  readonly onRetry?: () => void;
}

// The error pattern of the States board: what happened, what it means for the data, the next step. No stack traces.
export function ErrorState({ title, children, onRetry }: ErrorStateProps) {
  return (
    <div role="alert" className="mx-auto flex max-w-xl flex-col gap-2 rounded-lg border border-bad-border bg-bad-surface p-4 text-[13px]">
      <p className="font-semibold text-bad-text">{title}</p>
      {children && <div className="text-text-secondary">{children}</div>}
      {onRetry && <button type="button" className="btn self-start" onClick={onRetry}>Try again</button>}
    </div>
  );
}
