import type { TaskLog, TaskRun } from '../../../../api/workflows';
import { formatInstant } from '../../../../utils/instant';
import { PageSection } from '../ProjectPage';
import { duration, StateBadge } from './runState';

interface Props {
  readonly task: TaskRun;
  // Absent when the caller may not read logs.
  readonly logs?: readonly TaskLog[];
  readonly canReadLogs: boolean;
}

export function TaskDetail({ task, logs, canReadLogs }: Props) {
  return (
    <PageSection id="task-detail-title" testId="task-detail" title={`Task ${task.key}`}>
      {task.reason && <p className="text-[13px] text-text-secondary">Reason: {task.reason.replaceAll('_', ' ')}</p>}
      {task.error && <p className="text-[13px] text-bad-text">{task.error}</p>}
      {task.attempts.map((attempt) => (
        <div key={attempt.number} className="space-y-1">
          <p className="flex flex-wrap items-center gap-2 text-[13px] text-text-primary">
            Try {attempt.number} <StateBadge state={attempt.state} />
            <span className="text-text-tertiary">{formatInstant(attempt.startedAt)}, {duration(attempt.startedAt, attempt.endedAt)}</span>
          </p>
          {attempt.error && attempt.error !== task.error && <p className="text-[13px] text-bad-text">{attempt.error}</p>}
          {logs?.filter((l) => l.taskKey === task.key && l.attempt === attempt.number && l.log).map((l) => (
            <pre key={l.attempt} className="overflow-x-auto rounded-md border border-border-primary p-3 text-xs">{l.log}</pre>
          ))}
        </div>
      ))}
      {task.outputs !== undefined && task.outputs !== null && (
        <div className="space-y-1">
          <h3 className="text-xs text-text-tertiary">Output</h3>
          <pre className="overflow-x-auto rounded-md border border-border-primary p-3 text-xs">{JSON.stringify(task.outputs, null, 2)}</pre>
        </div>
      )}
      {!canReadLogs && <p className="text-[13px] text-text-secondary">Logs need the Developer role or above.</p>}
    </PageSection>
  );
}
