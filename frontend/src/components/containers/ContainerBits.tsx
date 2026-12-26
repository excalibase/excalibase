import { Loader2 } from 'lucide-react';
import { PageHeader } from '../ui/v2/PageParts';
import { LoadingRows } from '../project/v2/ProjectPage';
import { useAppHostingEnabled } from '../../hooks/useDeploymentMode';
import { cn } from '../../utils/cn';
import type { Tone } from './appCopy';
import type { StageNote } from '../../utils/stage';

const TONE_STYLE: Record<Tone, string> = {
  neutral: 'border-border-secondary text-text-secondary',
  progress: 'border-border-secondary bg-bg-tertiary text-text-primary',
  success: 'border-ok-border bg-ok-surface text-ok-text',
  error: 'border-bad-border bg-bad-surface text-bad-text',
  warning: 'border-warn-border bg-warn-surface text-warn-text',
};

interface ToneBadgeProps {
  readonly label: string;
  readonly tone: Tone;
  readonly testId?: string;
}

// The pill of the Design system board; the label says the state, the colour only repeats it.
export function ToneBadge({ label, tone, testId }: ToneBadgeProps) {
  return (
    <span
      className={cn('inline-flex items-center gap-1 whitespace-nowrap rounded-full border px-2 py-0.5 text-xs', TONE_STYLE[tone])}
      data-testid={testId}
    >
      {tone === 'progress' && <Loader2 className="h-3 w-3 animate-spin" aria-hidden="true" />}
      {label}
    </span>
  );
}

// The loading line of the States board: skeleton rows, announced politely.
export function Spinner() {
  return <LoadingRows label="Loading" />;
}

interface PageHeaderProps {
  readonly title: string;
  readonly subtitle: string;
  readonly actions?: React.ReactNode;
  readonly mark?: StageNote;
}

export function ContainersHeader({ title, subtitle, actions, mark }: PageHeaderProps) {
  return (
    <div className="mb-6">
      <PageHeader title={title} description={subtitle} mark={mark} actions={actions && <div className="flex flex-wrap items-center gap-2">{actions}</div>} />
    </div>
  );
}

// Every Containers page renders through this, so a server with hosting off
// shows an explanation instead of a page whose calls would all 404.
export function HostingGate({ children }: { readonly children: React.ReactNode }) {
  const { enabled, isLoading } = useAppHostingEnabled();
  if (isLoading) return <Spinner />;
  if (!enabled) {
    return (
      <div className="rounded-lg border border-dashed border-border-secondary px-4 py-8 text-center" data-testid="containers-unavailable">
        <p className="text-sm text-text-primary">
          Containers are not available here.
        </p>
        <p className="text-xs text-text-tertiary mt-1">An administrator can turn app hosting on.</p>
      </div>
    );
  }
  return <>{children}</>;
}

export const primaryButton = 'pri disabled:opacity-50';
export const secondaryButton = 'btn disabled:opacity-50';
