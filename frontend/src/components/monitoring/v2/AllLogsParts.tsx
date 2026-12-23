import { useEffect, useRef } from 'react';
import type { LogLine } from '../../../utils/logMerge';
import type { SourceStatus } from '../../../hooks/useAllLogs';
import { Alert } from '../../ui/v2/PageParts';
import { Notice } from '../../services/v2/sections';

const TIME_FORMAT: Intl.DateTimeFormatOptions = { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false };
const LEVEL_COLOR: Readonly<Record<string, string>> = { error: 'text-bad-text', warn: 'text-warn-text' };

// What each source has to say about its own answer. A failure is never shown as "no logs".
export function SourceMessages({ statuses }: { readonly statuses: readonly SourceStatus[] }) {
  return (
    <div className="space-y-2" data-testid="log-source-messages">
      {statuses.filter((s) => s.state === 'failed' || s.state === 'refused').map((s) => (
        <Alert key={s.id} testId={`log-source-${s.id}`}>{s.label}: {s.message}</Alert>
      ))}
      {statuses.filter((s) => s.state === 'notOffered').map((s) => <Notice key={s.id}>{s.label}: {s.message}</Notice>)}
      {statuses.flatMap((s) => s.notes.map((note) => <Notice key={`${s.id}-${note}`}>{s.label}: {note}</Notice>))}
    </div>
  );
}

// Log text is whatever the code printed, so it is only ever rendered as text: no markup, no links.
function Line({ line, withPod }: { readonly line: LogLine; readonly withPod: boolean }) {
  const when = line.timeMs === null ? null : new Date(line.timeMs);
  return (
    <li className={`flex flex-wrap gap-x-2 py-0.5 ${LEVEL_COLOR[line.level ?? ''] ?? 'text-text-secondary'}`}>
      {when && <time dateTime={when.toISOString()} className="shrink-0 text-text-tertiary">{when.toLocaleString(undefined, TIME_FORMAT)}</time>}
      <span className="shrink-0 self-start rounded bg-bg-secondary px-1.5 text-text-primary" data-testid="log-line-source">{withPod && line.pod ? `${line.sourceName} · ${line.pod}` : line.sourceName}</span>
      <span className="min-w-0 basis-full md:basis-0 md:flex-1 whitespace-pre-wrap break-words [overflow-wrap:anywhere]">{line.text}</span>
    </li>
  );
}

const SCROLL_BOX = 'overflow-y-auto rounded-lg border border-border-primary bg-bg-primary p-3 font-mono text-xs';

// The button keeps keyboard focus inside the scrolling box, so the arrow keys scroll it in every browser.
function ScrollBox({ label, height, testId, children }: { readonly label: string; readonly height: string; readonly testId?: string; readonly children: React.ReactNode }) {
  const box = useRef<HTMLDivElement>(null);
  return (
    <div ref={box} role="log" aria-live="off" aria-label={label} data-testid={testId} className={`${height} ${SCROLL_BOX}`}>
      <button
        type="button"
        onClick={() => box.current?.scrollTo({ top: box.current.scrollHeight })}
        className="sticky top-0 float-right rounded border border-border-primary bg-bg-secondary px-2 py-0.5 text-xs text-text-secondary hover:text-text-primary focus:outline-none focus:ring-2 focus:ring-purple-500"
      >
        Jump to newest
      </button>
      {children}
    </div>
  );
}

export function LogList({ lines, follow, podSources }: { readonly lines: readonly LogLine[]; readonly follow: boolean; readonly podSources: ReadonlySet<string> }) {
  const end = useRef<HTMLDivElement>(null);
  // Newest lines are at the bottom; a person following the log keeps them in view.
  const count = lines.length;
  useEffect(() => { if (follow && count > 0) end.current?.scrollIntoView?.({ block: 'end' }); }, [count, follow]);
  return (
    <ScrollBox label="Log lines" height="max-h-[600px]" testId="log-lines">
      <ol className="clear-right md:clear-none">{lines.map((line) => <Line key={line.key} line={line} withPod={podSources.has(line.sourceId)} />)}</ol>
      <div ref={end} />
    </ScrollBox>
  );
}

export function UntimedLines({ lines, podSources }: { readonly lines: readonly LogLine[]; readonly podSources: ReadonlySet<string> }) {
  if (lines.length === 0) return null;
  return (
    <section className="space-y-2" data-testid="log-untimed">
      <h2 className="text-sm font-semibold text-text-primary">Lines with no time ({lines.length})</h2>
      <p className="text-xs text-text-tertiary">The database sends some lines without a time. They cannot be placed in the order above and are listed as they came.</p>
      <ScrollBox label="Log lines with no time" height="max-h-64">
        <ol className="clear-right md:clear-none">{lines.map((line) => <Line key={line.key} line={line} withPod={podSources.has(line.sourceId)} />)}</ol>
      </ScrollBox>
    </section>
  );
}
