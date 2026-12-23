import { useState } from 'react';
import { Link, useParams } from 'react-router-dom';
import { isLive, useRevision, useRun, useRunLogs, useStopRun, type ExecutionDetail } from '../../../../api/workflows';
import { useProjectRole } from '../../../../hooks/useProjectRole';
import { useRouteProjectId } from '../../../../hooks/useRouteProjectId';
import { formatInstant } from '../../../../utils/instant';
import { serverErrorMessage } from '../../../../utils/serverError';
import { ConfirmModal } from '../../../ui/ConfirmModal';
import { ErrorState } from '../../../ui/v2/ErrorState';
import { Alert } from '../../../ui/v2/PageParts';
import { headRow, tableClass, tableWrap, td, th } from '../../../services/v2/sections';
import { LoadingRows, PageSection, ProjectPage } from '../ProjectPage';
import { columns } from './graph';
import { duration, StateBadge, stateLabel } from './runState';
import { TaskDetail } from './TaskDetail';

export function RunPage() {
  const projectId = useRouteProjectId();
  const { executionId = '' } = useParams<{ executionId: string }>();
  const run = useRun(projectId, executionId);
  if (run.data) return <Run projectId={projectId} detail={run.data} />;
  return (
    <ProjectPage testId="run-page" title={`Run ${executionId}`}>
      {run.isError
        ? <ErrorState title="The run could not be loaded" onRetry={() => { void run.refetch(); }}>{serverErrorMessage(run.error, 'Nothing was changed; try again in a moment.')}</ErrorState>
        : <LoadingRows label="Loading the run" />}
    </ProjectPage>
  );
}

function Run({ projectId, detail }: { readonly projectId: string; readonly detail: ExecutionDetail }) {
  const { execution, tasks, inputs, history } = detail;
  const { canDevelop } = useProjectRole(projectId);
  const revision = useRevision(projectId, execution.workflowId, execution.revision);
  const live = isLive(execution.state);
  const logs = useRunLogs(projectId, execution.id, canDevelop, live);
  const [chosen, setChosen] = useState<string | null>(null);
  const selected = tasks.find((t) => t.id === chosen);
  const definition = revision.data?.definition;
  const graph = columns(tasks, [...(definition?.tasks ?? []), ...(definition?.errors ?? [])]);
  return (
    <ProjectPage testId="run-page" title={`Run ${execution.id}`} description={`Revision ${execution.revision}, started ${execution.trigger === 'manual' ? 'by hand' : `by ${execution.trigger}`}.`}
      actions={canDevelop && live ? <StopRun projectId={projectId} executionId={execution.id} /> : undefined}>
      <Link className="text-[13px] text-accent-primary-hover hover:underline" to={`/project/${projectId}/workflows?view=runs`}>All runs</Link>
      <p className="flex flex-wrap items-center gap-3 text-[13px] text-text-secondary">
        <StateBadge state={execution.state} /> Created {formatInstant(execution.createdAt)}. Took {duration(execution.startedAt, execution.endedAt)}.
      </p>
      {execution.error && <Alert>{execution.error}</Alert>}
      <PageSection id="run-inputs-title" title="Inputs" testId="run-inputs">
        <pre className="overflow-x-auto text-xs">{JSON.stringify(inputs, null, 2)}</pre>
      </PageSection>
      <PageSection id="run-graph-title" title="Tasks" testId="run-graph">
        {revision.isLoading ? <LoadingRows label="Loading the task order" /> : <ol className="flex flex-col gap-3 md:flex-row md:overflow-x-auto">
          {graph.map((column) => (
            <li key={column[0].task.id} className="flex min-w-44 flex-col gap-2">
              {column.map(({ task, after }) => (
                <button key={task.id} type="button" aria-pressed={chosen === task.id} aria-label={`Show ${task.key}`} onClick={() => setChosen(task.id)}
                  className={`space-y-1 rounded-lg border p-3 text-left ${chosen === task.id ? 'border-purple-500' : 'border-border-primary'}`}>
                  <span className="block text-[13px] font-semibold text-text-primary">{task.key}</span>
                  <span className="block text-xs text-text-tertiary">{task.errorHandler ? 'on failure' : task.type}{after.length > 0 && <span className="block">after {after.join(', ')}</span>}</span>
                  <StateBadge state={task.state} />
                  <span className="ml-2 text-xs text-text-tertiary">{duration(task.startedAt, task.endedAt)}</span>
                </button>
              ))}
            </li>
          ))}
        </ol>}
      </PageSection>
      {logs.isError && <Alert>{serverErrorMessage(logs.error, 'The logs could not be read')}</Alert>}
      {selected && <TaskDetail task={selected} logs={logs.data} canReadLogs={canDevelop} />}
      <History detail={{ execution, tasks, inputs, history }} />
    </ProjectPage>
  );
}

function History({ detail }: { readonly detail: ExecutionDetail }) {
  const keys = new Map(detail.tasks.map((t) => [t.id, t.key]));
  return (
    <div className={tableWrap}>
      <table className={tableClass} aria-label="History">
        <thead><tr className={headRow}>{['When', 'What', 'Change', 'By'].map((h) => <th key={h} className={th}>{h}</th>)}</tr></thead>
        <tbody>
          {detail.history.map((entry, index) => (
            // eslint-disable-next-line react/no-array-index-key
            <tr key={index}>
              <td className={td}>{formatInstant(entry.at)}</td>
              <td className={td}>{entry.taskRunId ? keys.get(entry.taskRunId) : 'Run'}{entry.attempt ? `, try ${entry.attempt}` : ''}</td>
              <td className={td}>{entry.from ? `${stateLabel(entry.from)} → ${stateLabel(entry.to)}` : stateLabel(entry.to)}{entry.reason && ` (${entry.reason.replaceAll('_', ' ')})`}</td>
              <td className={td}>{entry.actor}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

function StopRun({ projectId, executionId }: { readonly projectId: string; readonly executionId: string }) {
  const stop = useStopRun(projectId, executionId);
  const [asking, setAsking] = useState(false);
  return (
    <>
      <button type="button" className="dng" onClick={() => setAsking(true)}>Stop run</button>
      {stop.isError && <Alert>{serverErrorMessage(stop.error, 'The run was not stopped')}</Alert>}
      <ConfirmModal open={asking} onClose={() => setAsking(false)} destructive title="Stop this run" confirmLabel="Stop it" loading={stop.isPending}
        message="Tasks that have not finished are stopped. What already ran is not undone."
        onConfirm={() => stop.mutate(undefined, { onSettled: () => setAsking(false) })} />
    </>
  );
}
