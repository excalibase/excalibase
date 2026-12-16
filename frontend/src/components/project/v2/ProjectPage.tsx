import type { ReactNode } from 'react';
import { PageHeader } from '../../ui/v2/PageParts';
import { PAGE_CONTAINER_CLASS } from '../../ui/v2/pageStyles';

interface Props {
  readonly title: string;
  readonly description?: string;
  readonly actions?: ReactNode;
  readonly testId: string;
  readonly children: ReactNode;
}

// The frame of a project-level page in the new shell: one h1, one width, one gap between sections.
export function ProjectPage({ title, description, actions, testId, children }: Props) {
  return (
    <div data-testid={testId} className={PAGE_CONTAINER_CLASS}>
      <PageHeader title={title} description={description} actions={actions} />
      {children}
    </div>
  );
}

// The States board's loading line: a skeleton row, announced politely.
export function LoadingRows({ label }: { readonly label: string }) {
  return (
    <div role="status" aria-label={label} className="space-y-2">
      <div className="h-10 animate-pulse rounded-lg bg-bg-tertiary" />
      <div className="h-10 animate-pulse rounded-lg bg-bg-tertiary" />
    </div>
  );
}

// The States board's empty state: one line of what is missing and why.
export function EmptyNote({ children, testId }: { readonly children: ReactNode; readonly testId?: string }) {
  return <p data-testid={testId} className="rounded-lg border border-dashed border-border-secondary px-4 py-6 text-center text-sm text-text-secondary">{children}</p>;
}

interface SectionProps {
  readonly id: string;
  readonly title: string;
  readonly tone?: 'default' | 'danger';
  readonly testId?: string;
  readonly children: ReactNode;
}

// A card of a project page: an h2 under the page's h1, in the tokens of the Design system.
export function PageSection({ id, title, tone = 'default', testId, children }: SectionProps) {
  const border = tone === 'danger' ? 'border-bad-border bg-bad-surface' : 'border-border-primary bg-bg-secondary';
  return (
    <section aria-labelledby={id} data-testid={testId} className={`space-y-3 rounded-lg border p-4 ${border}`}>
      <h2 id={id} className={`text-sm font-semibold ${tone === 'danger' ? 'text-bad-text' : 'text-text-primary'}`}>{title}</h2>
      {children}
    </section>
  );
}

// A flat card for a row of items side by side (no vertical gap between children, unlike PageSection).
export const ROW_CARD = 'rounded-lg border border-border-primary bg-bg-secondary p-4';
