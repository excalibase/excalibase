import { useState } from 'react';
import type { IsolationAction, IsolationResult, IsolationStatus } from '../../../api/adminDbIsolation';
import { useMoveDatabase, useIsolationStatus } from '../../../hooks/useDbIsolation';
import { useFeatureEnabled } from '../../../hooks/useDeploymentMode';
import { serverErrorMessage } from '../../../utils/serverError';
import { Notice, Panel } from '../analytics/AnalyticsKit';

// Isolate / restore of a database under attack (EXC-921): by hand, with a
// written reason, and reported only once the server read the move back.

export interface IsolationState {
  readonly enabled: boolean;
  readonly status?: IsolationStatus;
  readonly isLoading: boolean;
  readonly error: unknown;
}

export function useIsolationState(): IsolationState {
  const { enabled } = useFeatureEnabled('dbisolate');
  const query = useIsolationStatus(enabled);
  return { enabled, status: query.data, isLoading: query.isLoading, error: query.error };
}

export const isolationUsable = (state: IsolationState) => state.enabled && state.status?.available === true;

const addressNote = (address?: string) => (address ? ` (${address})` : '');

const COPY: Record<IsolationAction, { verb: string; confirm: (label: string) => string; done: (result: IsolationResult) => string }> = {
  isolate: {
    verb: 'Isolate',
    confirm: (label) => `Move ${label} to the quarantine address`,
    done: (result) => `${result.host} now points at ${result.dnsAddress ?? result.serviceAddress}; clients follow once cached DNS answers expire.`,
  },
  restore: {
    verb: 'Restore',
    confirm: (label) => `Move ${label} back to the shared address`,
    done: (result) => `${result.host} is back on the shared address${addressNote(result.serviceAddress)}.`,
  },
};

export function MoveControl({ projectId, label, action }: { readonly projectId: string; readonly label: string; readonly action: IsolationAction }) {
  const [open, setOpen] = useState(false);
  const [reason, setReason] = useState('');
  const move = useMoveDatabase(projectId, action);
  const copy = COPY[action];
  if (move.data) return <output className="block text-xs text-text-secondary">{copy.done(move.data)}</output>;
  if (!open) {
    return (
      <button type="button" onClick={() => setOpen(true)} className="px-2 py-1 text-xs rounded-md border border-border-primary">
        {`${copy.verb} ${label}`}
      </button>
    );
  }
  return (
    <form className="space-y-1" onSubmit={(event) => { event.preventDefault(); move.mutate(reason.trim()); }}>
      <label className="block text-xs text-text-tertiary">
        <span>Reason</span>
        <input value={reason} onChange={(event) => setReason(event.target.value)} maxLength={500} className="block w-full mt-1 px-2 py-1 text-sm rounded-md border border-border-primary bg-transparent" />
      </label>
      <div className="flex gap-2">
        <button type="submit" disabled={reason.trim() === '' || move.isPending} className="px-2 py-1 text-xs rounded-md border border-border-primary disabled:opacity-50">
          {copy.confirm(label)}
        </button>
        <button type="button" onClick={() => { setOpen(false); setReason(''); }} className="px-2 py-1 text-xs text-text-secondary">Cancel</button>
      </div>
      {move.error != null && <p role="alert" className="text-xs text-bad-text">{serverErrorMessage(move.error, `${copy.verb} failed`)}</p>}
    </form>
  );
}

// The action for one attacked database's row.
export function RowIsolation({ state, projectId, label }: { readonly state: IsolationState; readonly projectId: string; readonly label: string }) {
  if (!isolationUsable(state)) return null;
  const action: IsolationAction = state.status?.isolated.includes(projectId) ? 'restore' : 'isolate';
  return <MoveControl key={action} projectId={projectId} label={label} action={action} />;
}

// Why isolation cannot run, or every isolated database with its restore.
export function IsolationPanel({ state }: { readonly state: IsolationState }) {
  if (!state.enabled || state.isLoading) return null;
  if (state.error || !state.status) {
    return <Notice title="Isolation status" tone="bad">{serverErrorMessage(state.error, 'Isolation status could not be read')}</Notice>;
  }
  if (!state.status.available) {
    return <Notice title="Isolation unavailable">{state.status.reason}</Notice>;
  }
  if (state.status.isolated.length === 0) return null;
  return (
    <Panel title="Isolated databases" hint="On the quarantine address, with their own DNS record. Restore when the attack is over.">
      <ul className="space-y-2 text-sm">
        {state.status.isolated.map((projectId) => (
          <li key={projectId} className="flex flex-wrap items-center gap-2">
            <span className="font-mono text-xs">{projectId}</span>
            <MoveControl projectId={projectId} label={projectId} action="restore" />
          </li>
        ))}
      </ul>
    </Panel>
  );
}
