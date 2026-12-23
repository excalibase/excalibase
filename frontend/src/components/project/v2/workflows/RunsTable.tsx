import { Link } from 'react-router-dom';
import { useState } from 'react';
import { useRuns, useWorkflows } from '../../../../api/workflows';
import { formatInstant } from '../../../../utils/instant';
import { serverErrorMessage } from '../../../../utils/serverError';
import { ErrorState } from '../../../ui/v2/ErrorState';
import { headRow, tableClass, tableWrap, td, th } from '../../../services/v2/sections';
import { EmptyNote, LoadingRows } from '../ProjectPage';
import { duration, StateBadge, stateLabel } from './runState';

const STATES = ['QUEUED', 'RUNNING', 'PAUSED', 'KILLING', 'SUCCESS', 'WARNING', 'FAILED', 'KILLED'];
const TRIGGERS = ['manual', 'schedule', 'webhook', 'flow'];

interface FilterProps {
  readonly label: string;
  readonly value: string;
  readonly onChange: (value: string) => void;
  readonly options: readonly (readonly [string, string])[];
}

function Filter({ label, value, onChange, options }: FilterProps) {
  return (
    <label className="flex items-center gap-2 text-[13px] text-text-secondary">
      {label}
      <select className="inp h-9" value={value} onChange={(e) => onChange(e.target.value)}>
        <option value="">All</option>
        {options.map(([key, text]) => <option key={key} value={key}>{text}</option>)}
      </select>
    </label>
  );
}

// The project's runs, newest first; the list refreshes itself while any run is unfinished.
export function RunsTable({ projectId }: { readonly projectId: string }) {
  const [workflowId, setWorkflowId] = useState('');
  const [state, setState] = useState('');
  const [trigger, setTrigger] = useState('');
  const workflows = useWorkflows(projectId);
  const runs = useRuns(projectId, { workflowId, state, trigger });
  const names = new Map((workflows.data ?? []).map((w) => [w.id, w.name]));
  return (
    <div className="space-y-3">
      <div className="flex flex-wrap gap-4">
        <Filter label="Workflow" value={workflowId} onChange={setWorkflowId} options={[...names]} />
        <Filter label="State" value={state} onChange={setState} options={STATES.map((s) => [s, stateLabel(s)])} />
        <Filter label="Started by" value={trigger} onChange={setTrigger} options={TRIGGERS.map((t) => [t, t])} />
      </div>
      {runs.isLoading && <LoadingRows label="Loading runs" />}
      {runs.isError && <ErrorState title="The runs could not be loaded" onRetry={() => { void runs.refetch(); }}>{serverErrorMessage(runs.error, 'Nothing was changed; try again in a moment.')}</ErrorState>}
      {runs.isSuccess && runs.data.length === 0 && <EmptyNote>No runs match.</EmptyNote>}
      {runs.isSuccess && runs.data.length > 0 && (
        <div className={tableWrap}>
          <table className={tableClass} aria-label="Runs">
            <thead><tr className={headRow}>{['Run', 'Workflow', 'State', 'Trigger', 'Created', 'Took'].map((h) => <th key={h} className={th}>{h}</th>)}</tr></thead>
            <tbody>
              {runs.data.map((run) => (
                <tr key={run.id}>
                  <td className={td}><Link className="text-accent-primary-hover hover:underline" to={`/project/${projectId}/workflow-runs/${run.id}`}>{run.id}</Link></td>
                  <td className={td}>{names.get(run.workflowId) ?? 'Deleted workflow'}<span className="block text-xs text-text-tertiary">revision {run.revision}</span></td>
                  <td className={td}><StateBadge state={run.state} /></td>
                  <td className={td}>{run.trigger}</td>
                  <td className={td}>{formatInstant(run.createdAt)}</td>
                  <td className={td}>{duration(run.startedAt, run.endedAt)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  );
}
