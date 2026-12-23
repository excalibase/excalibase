import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen, waitFor } from '@testing-library/react';
import { projectPages } from '../../../layout/v2/useProjectPages';
import { WorkflowsLink } from './WorkflowsLink';
import { plane, renderTab } from '../../../services/v2/dbTabTestKit';
import { resetWorkflows } from './testKit';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), delete: vi.fn() } }));

const labels = (workflows: boolean) => projectPages('p1', { appHosting: false, workflows }, false, {}).map((p) => p.label);

beforeEach(() => resetWorkflows());

describe('Workflows in the navigation', () => {
  test('listed only where the installation has them', () => {
    expect(labels(true)).toContain('Workflows');
    expect(labels(false)).not.toContain('Workflows');
  });

  test('the project page links to them while the feature is on', async () => {
    renderTab(<WorkflowsLink projectId="p1" />);
    expect(await screen.findByRole('link', { name: 'Workflows' })).toHaveAttribute('href', '/project/p1/workflows');
  });

  test('and shows nothing while it is off', async () => {
    plane.features = {};
    const { container } = renderTab(<WorkflowsLink projectId="p1" />);
    await waitFor(() => expect(container).toBeEmptyDOMElement());
    const { api } = await import('../../../../api/client');
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/config'));
    await Promise.resolve();
    expect(screen.queryByRole('link', { name: 'Workflows' })).not.toBeInTheDocument();
  });
});
