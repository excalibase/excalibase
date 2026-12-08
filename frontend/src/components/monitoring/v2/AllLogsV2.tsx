import { useParams } from 'react-router-dom';
import { useQuery } from '@tanstack/react-query';
import { Loader2, Search } from 'lucide-react';
import { api } from '../../../api/client';
import { useAllLogs } from '../../../hooks/useAllLogs';
import { useProjectRole } from '../../../hooks/useProjectRole';
import type { DatabaseInstance } from '../../../types';
import { cn } from '../../../utils/cn';
import { LogDrainsCard } from '../../LogDrainsCard';
import { PageHeader } from '../../ui/v2/PageParts';
import { Notice } from '../../services/v2/sections';
import { LogList, SourceMessages, UntimedLines } from './AllLogsParts';

type Logs = ReturnType<typeof useAllLogs>;

function Controls({ logs }: { readonly logs: Logs }) {
  const { controls, ranges, sourceOptions } = logs;
  return (
    <div className="flex flex-wrap items-center gap-3">
      <div className="relative min-w-0 flex-1 basis-48">
        <Search className="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-text-tertiary" aria-hidden="true" />
        <input
          type="search"
          aria-label="Search logs"
          data-testid="log-search-input"
          value={controls.text}
          onChange={(e) => controls.setText(e.target.value)}
          placeholder="Search logs..."
          className="w-full rounded-lg border border-border-primary bg-bg-primary py-2 pl-9 pr-3 text-sm text-text-primary focus:outline-none focus:ring-2 focus:ring-purple-500"
        />
      </div>
      <label className="flex items-center gap-2 text-xs text-text-tertiary">
        <span>Source</span>
        <select
          value={controls.sourceId}
          onChange={(e) => controls.setSourceId(e.target.value)}
          className="max-w-48 rounded-lg border border-border-primary bg-bg-primary px-3 py-2 text-sm text-text-primary"
        >
          {sourceOptions.map((option) => <option key={option.id} value={option.id}>{option.label}</option>)}
        </select>
      </label>
      <fieldset className="flex overflow-hidden rounded-lg border border-border-primary">
        <legend className="sr-only">Time range</legend>
        {ranges.map((r) => (
          <button
            key={r.label}
            type="button"
            aria-pressed={r.label === controls.range}
            onClick={() => controls.setRange(r.label)}
            className={cn('px-3 py-2 text-xs font-medium', r.label === controls.range ? 'bg-purple-500 text-white' : 'bg-bg-primary text-text-tertiary hover:text-text-primary')}
          >
            {r.label}
          </button>
        ))}
      </fieldset>
      <label className="flex items-center gap-2 text-sm text-text-secondary">
        <input type="checkbox" checked={controls.follow} onChange={(e) => controls.setFollow(e.target.checked)} />
        <span>Follow</span>
      </label>
    </div>
  );
}

function Empty({ logs }: { readonly logs: Logs }) {
  if (logs.loading || logs.loaded > 0 && !logs.filteredOut) return null;
  if (logs.filteredOut) {
    return <Notice testId="log-filtered-out">No loaded line matches. Functions and apps are searched only in the {logs.loaded} lines loaded, so this does not show that nothing happened.</Notice>;
  }
  return <Notice testId="log-empty">The sources that answered returned no lines for this range. That does not show that nothing happened: see the notes above for what each source keeps.</Notice>;
}

function Body({ logs }: { readonly logs: Logs }) {
  return (
    <>
      <Controls logs={logs} />
      <p className="text-xs text-text-tertiary" data-testid="log-reach">
        The database keeps logs for the plan's retention. Functions keep only recent lines since their runtime last started. Apps keep what the container keeps. Database lines are searched on the server; functions and apps only in the lines loaded. Newest lines are at the bottom.
      </p>
      <SourceMessages statuses={logs.statuses} />
      {logs.omitted > 0 && <Notice testId="log-omitted">{logs.omitted} more functions or apps were not read. Pick a source to read it.</Notice>}
      {logs.leftOut > 0 && <Notice testId="log-left-out">{logs.leftOut} older lines were not kept: the page holds the newest 3000 timed lines and the newest 3000 lines with no time.</Notice>}
      {logs.loading && <div className="flex justify-center py-8"><Loader2 className="h-6 w-6 animate-spin text-purple-400" aria-label="Loading logs" /></div>}
      {logs.timed.length > 0 && <LogList lines={logs.timed} follow={logs.controls.follow} podSources={logs.multiPodSources} />}
      <UntimedLines lines={logs.untimed} podSources={logs.multiPodSources} />
      <Empty logs={logs} />
    </>
  );
}

// The project's database, function and app logs in one list by time.
export function AllLogsV2() {
  const { projectId = '' } = useParams<{ projectId: string }>();
  const role = useProjectRole(projectId);
  const instance = useQuery({
    queryKey: ['instance', projectId],
    queryFn: async () => (await api.get<DatabaseInstance>(`/provision/${projectId}`)).data,
    enabled: !!projectId,
    staleTime: 30_000,
  });
  const ready = !role.isLoading && !instance.isLoading;
  const allowed = ready && role.canDevelop;
  const logs = useAllLogs({ projectId, hasDatabase: instance.data?.noDatabase !== true, allowed });
  return (
    <div className="space-y-4" data-testid="log-explorer-page">
      <PageHeader title="Logs" description="Recent output of this project's database, functions and apps in one list." />
      {!ready && <Loader2 className="mx-auto h-6 w-6 animate-spin text-purple-400" aria-label="Loading" />}
      {ready && !role.canDevelop && (
        <Notice testId="logs-need-developer">{role.failed ? 'Your role in this project could not be read, so no logs are shown.' : 'Reading logs needs the Developer role: logs can hold what the code printed.'}</Notice>
      )}
      {allowed && <Body logs={logs} />}
      <LogDrainsCard projectId={projectId} />
    </div>
  );
}
