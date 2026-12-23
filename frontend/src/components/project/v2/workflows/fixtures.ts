import type { ExecutionDetail, Workflow, WorkflowExecution } from '../../../../api/workflows';

export const SOURCE = 'id: daily\nname: Daily report\ntasks:\n  - id: hello\n    type: log\n    message: hi\n';

export const workflow = (extra: Partial<Workflow> = {}): Workflow => ({
  id: 'wf_1', slug: 'daily', name: 'Daily report', currentRevision: 2, enabled: true,
  createdAt: '2026-12-20T10:00:00Z', updatedAt: '2026-12-21T10:00:00Z', ...extra,
});

export const run = (extra: Partial<WorkflowExecution> = {}): WorkflowExecution => ({
  id: 'wfx_1', workflowId: 'wf_1', revision: 2, state: 'SUCCESS', trigger: 'manual', startedBy: 'u',
  createdAt: '2026-12-22T10:00:00Z', startedAt: '2026-12-22T10:00:01Z', endedAt: '2026-12-22T10:00:05Z', ...extra,
});

export const detail = (extra: Partial<WorkflowExecution> = {}): ExecutionDetail => ({
  execution: run(extra),
  inputs: { day: 'monday' },
  tasks: [
    { id: 't1', key: 'fetch', type: 'log', state: 'SUCCESS', outputs: { rows: 3 },
      startedAt: '2026-12-22T10:00:01Z', endedAt: '2026-12-22T10:00:02Z',
      attempts: [{ number: 1, state: 'SUCCESS', startedAt: '2026-12-22T10:00:01Z', endedAt: '2026-12-22T10:00:02Z' }] },
    { id: 't2', key: 'report', type: 'log', state: 'FAILED', error: 'boom', attempts: [
      { number: 1, state: 'FAILED', error: 'first boom', startedAt: '2026-12-22T10:00:02Z' },
      { number: 2, state: 'FAILED', error: 'boom', startedAt: '2026-12-22T10:00:03Z' },
    ] },
  ],
  history: [{ taskRunId: 't2', attempt: 2, from: 'RUNNING', to: 'FAILED', actor: 'system', at: '2026-12-22T10:00:04Z' }],
});
