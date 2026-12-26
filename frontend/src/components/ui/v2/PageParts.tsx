import { PAGE_TITLE_CLASS } from './pageStyles';
import { BetaMark } from './BetaMark';
import type { StageNote } from '../../../utils/stage';

interface PageHeaderProps {
  readonly title: string;
  readonly description?: string;
  readonly actions?: React.ReactNode;
  // Marks the page "Alpha" or "Beta" beside its title, with a sentence saying what that means.
  readonly mark?: StageNote;
}

// The top of a Studio v2 project page: one h1, a line saying what the page is for, and the page's actions.
export function PageHeader({ title, description, actions, mark }: PageHeaderProps) {
  return (
    <header className="flex flex-wrap items-end justify-between gap-3">
      <div className="min-w-0">
        <div className="flex items-center gap-2">
          <h1 className={PAGE_TITLE_CLASS}>{title}</h1>
          {mark && <BetaMark stage={mark.stage} />}
        </div>
        {description && <p className="text-sm text-text-secondary">{description}</p>}
        {mark && <p role="note" className="text-xs text-text-secondary">{mark.note}</p>}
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
