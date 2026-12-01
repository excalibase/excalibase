import { AlertTriangle, Info, OctagonAlert, X } from 'lucide-react';
import { cn } from '../../../utils/cn';
import type { ActiveNotice, NoticeLevel } from '../../../api/notices';

const LEVEL: Record<NoticeLevel, { tone: string; icon: typeof Info; label: string }> = {
  info: { tone: 'border-blue-500/30 bg-blue-500/10 text-blue-800 dark:text-blue-300', icon: Info, label: 'Notice' },
  warning: { tone: 'border-amber-500/40 bg-amber-500/10 text-amber-800 dark:text-amber-300', icon: AlertTriangle, label: 'Warning' },
  incident: { tone: 'border-red-500/40 bg-red-500/10 text-red-800 dark:text-red-300', icon: OctagonAlert, label: 'Incident' },
};

// Only an https address becomes a link; anything else is left out rather than trusted.
export function safeNoticeLink(link: string | undefined): string | undefined {
  if (!link) return undefined;
  try {
    const url = new URL(link);
    return url.protocol === 'https:' && !url.username && !url.password ? url.href : undefined;
  } catch {
    return undefined;
  }
}

interface NoticeViewProps {
  readonly notice: Pick<ActiveNotice, 'text' | 'level' | 'link'>;
  // Absent in a preview, which has nothing to dismiss.
  readonly onDismiss?: () => void;
}

// One slim bar, coloured by level. The text is a React child, so it is always plain text, never HTML.
export function NoticeView({ notice, onDismiss }: NoticeViewProps) {
  const { tone, icon: Icon, label } = LEVEL[notice.level];
  const link = safeNoticeLink(notice.link);
  return (
    <output data-testid="notice-bar" data-level={notice.level} className={cn('flex w-full items-start gap-x-3 border-b px-4 py-2 text-sm', tone)}>
      <Icon className="mt-0.5 h-4 w-4 shrink-0" aria-hidden="true" />
      <span className="min-w-0 flex-1 break-words">
        <span className="sr-only">{label}: </span>
        {notice.text}
        {link && (
          <>
            {' '}
            <a href={link} target="_blank" rel="noopener noreferrer" className="font-medium underline">Details</a>
          </>
        )}
      </span>
      {onDismiss && (
        <button type="button" onClick={onDismiss} aria-label="Dismiss notice" className="-m-1 shrink-0 rounded p-2 hover:bg-black/10 dark:hover:bg-white/10">
          <X className="h-4 w-4" aria-hidden="true" />
        </button>
      )}
    </output>
  );
}
