import { Loader2, Search } from 'lucide-react';
import { keptFor, LOG_LEVELS, lineColor, useLogExplorer, type LogLevel } from '../../../hooks/useLogExplorer';
import { sentence } from '../../../utils/sentence';
import { serverErrorMessage } from '../../../utils/serverError';
import type { DatabaseInstance } from '../../../types';
import { cn } from '../../../utils/cn';
import { LogDrainsCard } from '../../LogDrainsCard';
import { Notice, Section } from './sections';

type Explorer = ReturnType<typeof useLogExplorer>;

function Toolbar({ explorer }: { readonly explorer: Explorer }) {
  const { search, setSearch, level, setLevel, live, setLive, ranges, range, setRangeLabel } = explorer;
  return (
    <div className="flex flex-wrap items-center gap-2">
      <label className="flex min-h-9 min-w-0 flex-1 basis-64 items-center gap-2 rounded-lg border border-border-secondary bg-bg-tertiary px-3">
        <Search className="h-3.5 w-3.5 shrink-0 text-text-tertiary" aria-hidden="true" />
        <input
          type="search"
          aria-label="Search logs"
          value={search}
          onChange={(e) => setSearch(e.target.value)}
          placeholder="Search log text"
          className="min-w-0 flex-1 bg-transparent text-text-primary outline-none"
        />
      </label>
      <label className="flex items-center gap-1.5 text-text-tertiary">Level
        <select aria-label="Level" className="inp" value={level} onChange={(e) => setLevel(e.target.value as LogLevel)}>
          {LOG_LEVELS.map((option) => <option key={option}>{option}</option>)}
        </select>
      </label>
      <div className="inline-flex overflow-hidden rounded-lg border border-border-primary">
        {ranges.map((r) => (
          <button
            key={r.label}
            type="button"
            aria-pressed={r.label === range.label}
            onClick={() => setRangeLabel(r.label)}
            className={cn('px-3 py-2 text-xs font-medium', r.label === range.label ? 'bg-accent-primary/20 text-text-primary' : 'text-text-secondary hover:bg-surface-hover')}
          >
            {r.label}
          </button>
        ))}
      </div>
      <label className="flex min-h-9 items-center gap-2"><input type="checkbox" role="switch" aria-label="Live tail" checked={live} onChange={(e) => setLive(e.target.checked)} /> Live tail</label>
    </div>
  );
}

function Lines({ explorer }: { readonly explorer: Explorer }) {
  const { isLoading, error, logLines, search } = explorer;
  if (isLoading) return <div className="flex justify-center py-10"><Loader2 className="h-6 w-6 animate-spin text-purple-400" aria-hidden="true" /></div>;
  if (error) return <p role="alert" className="py-8 text-center text-sm text-red-400">{serverErrorMessage(error, 'The logs could not be loaded')}</p>;
  if (logLines.length === 0) return <p className="py-8 text-center text-sm text-text-tertiary">{search ? 'No matching log lines' : 'No logs available'}</p>;
  return (
    <div className="max-h-[28rem] space-y-0.5 overflow-y-auto p-3 font-mono text-xs">
      {logLines.map((line, i) => (
        <div key={`log-${i}-${line.slice(0, 30)}`} className={cn('whitespace-pre-wrap break-words py-0.5', lineColor(line))}>{line}</div>
      ))}
    </div>
  );
}

// Search and filter the database's log lines, then where they are sent on.
export function DbLogsTab({ project }: { readonly project: DatabaseInstance }) {
  const explorer = useLogExplorer(project.projectId, { liveByDefault: false });
  if (explorer.notOffered) {
    return (
      <div className="space-y-5" data-testid="db-logs">
        <Notice testId="logs-not-offered">{sentence(explorer.notOffered)}</Notice>
        <LogDrainsCard projectId={project.projectId} />
      </div>
    );
  }
  return (
    <div className="space-y-5" data-testid="db-logs">
      <Section id="db-logs-title" title="Logs">
        <Toolbar explorer={explorer} />
        {explorer.retentionHours ? (
          <p className="text-xs text-text-tertiary" data-testid="log-retention">Logs are kept for {keptFor(explorer.retentionHours)} on this plan.</p>
        ) : null}
        <div className="overflow-hidden rounded-lg border border-border-primary bg-bg-primary">
          <div className="flex bg-surface-card px-3 py-2 text-xs text-text-tertiary">
            <span>{explorer.logLines.length === 1 ? '1 line' : `${explorer.logLines.length} lines`}</span>
            <span className="ml-auto">Live tail is {explorer.live ? 'on' : 'off'}</span>
          </div>
          <Lines explorer={explorer} />
        </div>
      </Section>
      <LogDrainsCard projectId={project.projectId} />
    </div>
  );
}
