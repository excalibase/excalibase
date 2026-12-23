import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { WorkflowsPage } from './WorkflowsPage';
import { api } from '../../../../api/client';
import { plane, renderTab } from '../../../services/v2/dbTabTestKit';
import { BASE, resetWorkflows } from './testKit';
import { run, workflow } from './fixtures';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), delete: vi.fn() } }));

const open = (path = '/project/p1') => renderTab(<WorkflowsPage />, path);

beforeEach(() => resetWorkflows());

describe('Workflows page', () => {
  test('lists the workflows with a way to the editor and to a new one', async () => {
    open();
    expect(await screen.findByRole('link', { name: 'Daily report' })).toHaveAttribute('href', '/project/p1/workflows/wf_1');
    expect(screen.getByRole('heading', { level: 1, name: 'Workflows' })).toBeInTheDocument();
    expect(await screen.findByRole('link', { name: 'New workflow' })).toHaveAttribute('href', '/project/p1/workflows/new');
  });

  test('a developer disables a workflow', async () => {
    open();
    await userEvent.click(await screen.findByRole('button', { name: 'Disable Daily report' }));
    expect(api.post).toHaveBeenCalledWith(`${BASE}/workflows/wf_1/disable`, undefined);
  });

  test('a disabled workflow says so and can be enabled', async () => {
    plane.routes[`${BASE}/workflows/`] = { workflows: [workflow({ enabled: false })] };
    open();
    expect(await screen.findByText('Disabled')).toBeInTheDocument();
    await userEvent.click(await screen.findByRole('button', { name: 'Enable Daily report' }));
    expect(api.post).toHaveBeenCalledWith(`${BASE}/workflows/wf_1/enable`, undefined);
  });

  test('a viewer reads the list with nothing to change', async () => {
    resetWorkflows('viewer');
    open();
    expect(await screen.findByTestId('workflows-read-only')).toHaveTextContent('Developer role');
    expect(screen.getByRole('link', { name: 'Daily report' })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'New workflow' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Disable Daily report' })).not.toBeInTheDocument();
  });

  test('says when there is none yet', async () => {
    plane.routes[`${BASE}/workflows/`] = { workflows: [] };
    open();
    expect(await screen.findByText('No workflows in this project.')).toBeInTheDocument();
  });

  test('says why the list could not be read', async () => {
    plane.failing.add(`${BASE}/workflows/`);
    open();
    expect(await screen.findByText('The server said no')).toBeInTheDocument();
  });

  test('the Runs tab lists runs by workflow name and filters them by state', async () => {
    open('/project/p1?view=runs');
    const table = await screen.findByRole('table', { name: 'Runs' });
    expect(within(table).getByRole('link', { name: 'wfx_1' })).toHaveAttribute('href', '/project/p1/workflow-runs/wfx_1');
    await waitFor(() => expect(within(table).getByText('Daily report')).toBeInTheDocument());
    expect(within(table).getByText('Succeeded')).toBeInTheDocument();
    plane.routes[`${BASE}/workflow-executions/*`] = { executions: [run({ id: 'wfx_2', state: 'FAILED' })] };
    await userEvent.selectOptions(screen.getByLabelText('State'), 'FAILED');
    expect(await screen.findByRole('link', { name: 'wfx_2' })).toBeInTheDocument();
    expect(api.get).toHaveBeenCalledWith(`${BASE}/workflow-executions/?state=FAILED`);
  });
});
