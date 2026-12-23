import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { RunDialog } from './RunDialog';
import { RunsTable } from './RunsTable';
import { runValues } from './runInputs';
import { lineDiff } from './lineDiff';
import { columns } from './graph';
import { duration } from './runState';
import { api } from '../../../../api/client';
import { plane, renderTab } from '../../../services/v2/dbTabTestKit';
import { BASE, resetWorkflows } from './testKit';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), delete: vi.fn() } }));

beforeEach(() => resetWorkflows());

describe('parts of the workflow pages', () => {
  test('a workflow without inputs says so', async () => {
    renderTab(<RunDialog projectId="p1" workflowId="wf_1" inputs={[]} onClose={() => {}} />);
    expect(await screen.findByText('This workflow takes no inputs.')).toBeInTheDocument();
  });

  test('the runs can be narrowed by workflow and by trigger', async () => {
    plane.routes[`${BASE}/workflow-executions/*`] = { executions: [] };
    renderTab(<RunsTable projectId="p1" />);
    expect(await screen.findByText('No runs match.')).toBeInTheDocument();
    await screen.findByRole('option', { name: 'Daily report' });
    await userEvent.selectOptions(screen.getByLabelText('Workflow'), 'wf_1');
    await userEvent.selectOptions(screen.getByLabelText('Started by'), 'manual');
    expect(api.get).toHaveBeenCalledWith(`${BASE}/workflow-executions/?workflowId=wf_1&trigger=manual`);
  });

  test('run values: empty fields are left out, others are typed', () => {
    const inputs = [{ id: 'a', type: 'STRING' }, { id: 'b', type: 'INT' }, { id: 'c', type: 'BOOL' }, { id: 'd', type: 'JSON' }, { id: 'e', type: 'STRING' }] as const;
    expect(runValues(inputs, { a: '5', b: '5', c: 'true', d: '{oops' })).toEqual({ a: '5', b: 5, c: true, d: '{oops' });
  });

  test('a line diff keeps what did not change', () => {
    expect(lineDiff('a\nb\nc', 'a\nc\nd').map((l) => l.mark + l.text)).toEqual([' a', '-b', ' c', '+d']);
  });

  test('tasks are placed after what they depend on, and a loop does not hang', () => {
    const task = (key: string) => ({ id: key, key, type: 'log', state: 'WAITING', attempts: [] });
    const placed = columns([task('a'), task('b'), task('c')], [
      { key: 'a', type: 'log' }, { key: 'b', type: 'log', dependsOn: ['a', 'c'] }, { key: 'c', type: 'log', dependsOn: ['b'] },
    ]);
    expect(placed[0].map((n) => n.task.key)).toContain('a');
    expect(placed.flat()).toHaveLength(3);
  });

  test('a duration needs both ends', () => {
    expect(duration('2026-12-22T10:00:00Z', '2026-12-22T10:00:00.250Z')).toBe('250 ms');
    expect(duration('2026-12-22T10:00:00Z', '2026-12-22T10:02:05Z')).toBe('2 min 5 s');
    expect(duration(undefined, '2026-12-22T10:02:05Z')).toBe('—');
  });
});
