import type { ReactNode } from 'react';
import { useStudioV2 } from '../../../hooks/useDeploymentMode';
import { PAGE_TITLE_CLASS } from './pageStyles';

interface PageTitleRowProps {
  // The heading the page has always had, kept while studio_v2 is off.
  readonly oldTitle: string;
  readonly title: string;
  readonly description: string;
  // The page's actions, on the right of the title.
  readonly children?: ReactNode;
}

// The top row of a database page: the old h3 with the flag off, and with studio_v2 the page's h1 with a line saying
// what the page is for. The row wraps on a phone only with the flag on, so the current layout is unchanged.
export function PageTitleRow({ oldTitle, title, description, children }: PageTitleRowProps) {
  const { enabled } = useStudioV2();
  if (!enabled) {
    return (
      <div className="flex items-center justify-between mb-4">
        <h3 className="text-lg font-semibold text-text-primary">{oldTitle}</h3>
        {children}
      </div>
    );
  }
  return (
    <div className="flex flex-wrap items-center justify-between gap-3 mb-4">
      <div className="min-w-0">
        <h1 className={PAGE_TITLE_CLASS}>{title}</h1>
        <p className="text-sm text-text-secondary">{description}</p>
      </div>
      {children}
    </div>
  );
}
