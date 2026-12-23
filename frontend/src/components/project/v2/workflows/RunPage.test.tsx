import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { RunPage } from './RunPage';
import { api } from '../../../../api/client';
import { plane } from '../../../services/v2/dbTabTestKit';
import { BASE, resetWorkflows } from './testKit';
import { detail } from './fixtures';
import { renderAt } from './render';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), delete: vi.fn() } }));

const open = () => renderAt(<RunPage />, '/project/:projectId/workflow-runs/:executionId', '/project/p1/workflow-runs/wfx_1');

const RUN = `${BASE}/workflow-executions/wfx_1`;

beforeEach(() => {
  resetWorkflows();
  plane.routes[RUN] = detail({ state: 'FAILED', error: 'task report failed' });
  plane.routes[`${RUN}/logs`] = { logs: [{ taskKey: 'fetch', attempt: 1, state: 'SUCCESS', log: 'fetched 3 rows' }] };
  plane.routes[`${BASE}/workflows/wf_1/revisions/2`] = { revision: 2, source: '', definition: { tasks: [
    { key: 'fetch', type: 'log' }, { key: 'report', type: 'log', dependsOn: ['fetch'] },
  ] } };
});

describe('Run page', () => {
  test('shows state, inputs, the failure and every task in dependency order', async () => {
    open();
    expect(await screen.findByText('task report failed')).toBeInTheDocument();
    expect(screen.getByRole('heading', { level: 1, name: 'Run wfx_1' })).toBeInTheDocument();
    expect(screen.getByTestId('run-inputs')).toHaveTextContent('monday');
    const graph = screen.getByTestId('run-graph');
    await waitFor(() => expect(within(graph).getByText('after fetch')).toBeInTheDocument());
    expect(graph.textContent!.indexOf('fetch')).toBeLessThan(graph.textContent!.indexOf('report'));
  });

  test('a task opens to its tries, output and logs', async () => {
    open();
    await userEvent.click(await screen.findByRole('button', { name: 'Show report' }));
    const panel = screen.getByTestId('task-detail');
    expect(panel).toHaveTextContent('first boom');
    expect(panel).toHaveTextContent('Try 2');
    await userEvent.click(screen.getByRole('button', { name: 'Show fetch' }));
    expect(screen.getByTestId('task-detail')).toHaveTextContent('"rows": 3');
    expect(await screen.findByText('fetched 3 rows')).toBeInTheDocument();
  });

  test('the history lists each state change', async () => {
    open();
    expect(await screen.findByRole('table', { name: 'History' })).toHaveTextContent('report');
  });

  test('a running run can be stopped after confirming', async () => {
    plane.routes[RUN] = detail({ state: 'RUNNING' });
    open();
    await userEvent.click(await screen.findByRole('button', { name: 'Stop run' }));
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Stop it' }));
    expect(api.post).toHaveBeenCalledWith(`${RUN}/kill`);
  });

  test('a finished run has nothing to stop', async () => {
    open();
    await screen.findByText('task report failed');
    expect(screen.queryByRole('button', { name: 'Stop run' })).not.toBeInTheDocument();
  });

  test('a viewer reads the run without logs or the stop button', async () => {
    resetWorkflows('viewer');
    plane.routes[RUN] = detail({ state: 'RUNNING' });
    open();
    await userEvent.click(await screen.findByRole('button', { name: 'Show fetch' }));
    expect(await screen.findByTestId('task-detail')).toHaveTextContent('Logs need the Developer role');
    expect(screen.queryByRole('button', { name: 'Stop run' })).not.toBeInTheDocument();
    expect(api.get).not.toHaveBeenCalledWith(`${RUN}/logs`);
  });
});
