import { useState } from 'react';
import { Link, useParams } from 'react-router-dom';
import { ConfirmModal } from '../../ui/ConfirmModal';
import { ErrorState } from '../../ui/v2/ErrorState';
import { Alert } from '../../ui/v2/PageParts';
import {
  useDisableAllRealtime, useDisableRealtimeTable, useEnableAllRealtime, useEnableRealtimeTable, useRealtimeTables,
} from '../../../hooks/useRealtime';
import { useLiveProject } from '../../../hooks/useLiveCollections';
import { serverErrorMessage } from '../../../utils/serverError';
import { EmptyNote, LoadingRows, ProjectPage, ROW_CARD } from './ProjectPage';
import { RoleGate, RoleReason } from '../../shared/RoleGate';
import { LiveCollections } from './live/LiveCollections';

type Confirm = 'enable-all' | 'disable-all' | null;
const ENABLE_ALL = 'enable-all';
const DISABLE_ALL = 'disable-all';

// Which tables stream row changes: opt in per table, or all at once.
export function RealtimeV2() {
  const { projectId = '' } = useParams<{ projectId: string }>();
  const tables = useRealtimeTables(projectId);
  const enableTable = useEnableRealtimeTable(projectId);
  const disableTable = useDisableRealtimeTable(projectId);
  const enableAll = useEnableAllRealtime(projectId);
  const disableAll = useDisableAllRealtime(projectId);
  const [search, setSearch] = useState('');
  const [onlyEnabled, setOnlyEnabled] = useState(false);
  const [confirm, setConfirm] = useState<Confirm>(null);
  const live = useLiveProject(projectId);

  const failed = [enableTable, disableTable, enableAll, disableAll].find((mutation) => mutation.isError);
  const all = tables.data ?? [];
  const enabledCount = all.filter((t) => t.enabled).length;
  const q = search.toLowerCase();
  const rows = all.filter((t) => (!onlyEnabled || t.enabled) && (!q || t.schema.toLowerCase().includes(q) || t.table.toLowerCase().includes(q)));
  const pendingTable = enableTable.variables?.table ?? disableTable.variables?.table;
  const togglePending = enableTable.isPending || disableTable.isPending;

  return (
    <ProjectPage testId="realtime-page" title="Realtime"
      description="Stream row-level changes for the tables you opt in. Subscribers receive INSERT, UPDATE and DELETE events over WebSocket."
      actions={live.sqlReplaced ? undefined : (
        <RoleGate projectId={projectId} need="developer" what="changing realtime" quiet>
          <div className="flex gap-2">
            <button type="button" className="btn" data-testid="realtime-disable-all" disabled={enabledCount === 0 || disableAll.isPending} onClick={() => setConfirm(DISABLE_ALL)}>Disable all</button>
            <button type="button" className="pri" data-testid="realtime-enable-all" disabled={enabledCount === all.length || all.length === 0 || enableAll.isPending} onClick={() => setConfirm(ENABLE_ALL)}>Enable all</button>
          </div>
        </RoleGate>
      )}>
      <p className="text-xs text-text-secondary" data-testid="realtime-origins">
        A web page receives events only when its address is listed under Allowed origins in{' '}
        <Link to={`/project/${projectId}/settings`} className="text-accent-primary-hover underline">Settings</Link>. Without that the connection is refused, and the browser does not say why.
      </p>
      {live.documents && <LiveCollections projectId={projectId} />}
      {!live.sqlReplaced && <>
      <RoleReason projectId={projectId} need="developer" what="changing realtime" />
      <div className={`${ROW_CARD} flex flex-wrap items-center justify-between`}>
        <span className="text-sm" data-testid="realtime-counter"><b>{enabledCount}</b> of <b>{all.length}</b> tables enabled</span>
        <label className="flex items-center gap-2 text-xs text-text-secondary">
          <input type="checkbox" checked={onlyEnabled} onChange={(e) => setOnlyEnabled(e.target.checked)} data-testid="realtime-filter-enabled" />
          Show only enabled
        </label>
      </div>
      <input type="search" aria-label="Filter by schema or table" placeholder="Filter by schema or table..." className="inp w-full" value={search}
        onChange={(e) => setSearch(e.target.value)} data-testid="realtime-search" />
      {failed && <Alert testId="realtime-error">{serverErrorMessage(failed.error, 'Realtime was not changed')}</Alert>}
      {tables.isLoading && <LoadingRows label="Loading tables" />}
      {tables.isError && (
        <ErrorState title="The tables could not be read" onRetry={() => { void tables.refetch(); }}>{serverErrorMessage(tables.error, 'Nothing was changed; try again in a moment.')}</ErrorState>
      )}
      {tables.isSuccess && rows.length === 0 && <EmptyNote>{search || onlyEnabled ? 'No tables match the filter.' : 'No user tables yet.'}</EmptyNote>}
      <ul className="space-y-2" data-testid="realtime-list">
        {rows.map((t) => {
          const id = `${t.schema}-${t.table}`;
          return (
            <li key={id} data-testid={`realtime-row-${id}`} className={`${ROW_CARD} flex items-center justify-between`}>
              <code className="min-w-0 truncate text-[13px]"><span className="text-text-tertiary">{t.schema}.</span>{t.table}</code>
              <RoleGate projectId={projectId} need="developer" what="changing realtime" quiet>
                <label className="flex items-center gap-2 text-xs text-text-secondary">
                  <input type="checkbox" role="switch" aria-label={`${t.schema}.${t.table}`} checked={t.enabled} data-testid={`realtime-toggle-${id}`}
                    disabled={togglePending && pendingTable === t.table}
                    onChange={() => (t.enabled ? disableTable : enableTable).mutate({ schema: t.schema, table: t.table })} />
                  {t.enabled ? 'Enabled' : 'Disabled'}
                </label>
              </RoleGate>
            </li>
          );
        })}
      </ul>
      </>}
      <ConfirmModal open={confirm === ENABLE_ALL} onClose={() => setConfirm(null)} confirmLabel="Enable all" loading={enableAll.isPending}
        onConfirm={() => enableAll.mutate(undefined, { onSettled: () => setConfirm(null) })}
        title="Enable realtime for all tables?"
        message={`This will start streaming WAL changes for ${all.length === 1 ? 'the 1 user table' : `all ${all.length} user tables`}. Postgres CPU usage and WAL volume will increase. You can disable per-table afterward.`} />
      <ConfirmModal open={confirm === DISABLE_ALL} onClose={() => setConfirm(null)} confirmLabel="Disable all" destructive loading={disableAll.isPending}
        onConfirm={() => disableAll.mutate(undefined, { onSettled: () => setConfirm(null) })}
        title="Disable realtime for all tables?"
        message={`Subscribers will stop receiving change events for ${enabledCount === 1 ? 'the 1 enabled table' : `all ${enabledCount} enabled tables`}. In-flight events already in NATS are not retracted.`} />
    </ProjectPage>
  );
}
