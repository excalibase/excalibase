import { PAGE_TITLE_CLASS } from './pageStyles';

interface PageHeaderProps {
  readonly title: string;
  readonly description?: string;
  readonly actions?: React.ReactNode;
}

// The top of a Studio v2 project page: one h1, a line saying what the page is for, and the page's actions.
export function PageHeader({ title, description, actions }: PageHeaderProps) {
  return (
    <header className="flex flex-wrap items-end justify-between gap-3">
      <div className="min-w-0">
        <h1 className={PAGE_TITLE_CLASS}>{title}</h1>
        {description && <p className="text-sm text-text-secondary">{description}</p>}
      </div>
      {actions}
    </header>
  );
}

// A failure, with the server's reason, announced to assistive technology.
export function Alert({ children, testId }: { readonly children: React.ReactNode; readonly testId?: string }) {
  return (
    <p role="alert" data-testid={testId} className="rounded-lg border border-bad-border bg-bad-surface px-4 py-3 text-sm text-bad-text">
      {children}
    </p>
  );
}

// Said where the person's role allows reading but not changing.
export function ReadOnlyNote({ children, testId }: { readonly children: React.ReactNode; readonly testId: string }) {
  return (
    <p data-testid={testId} className="rounded-lg border border-border-primary bg-bg-secondary px-4 py-3 text-sm text-text-secondary">
      {children}
    </p>
  );
}
