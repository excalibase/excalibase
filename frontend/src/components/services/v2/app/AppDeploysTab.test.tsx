import { beforeEach, describe, expect, test, vi } from 'vitest';
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { api } from '../../../../api/client';
import { renderApp, setupApi, world } from './appTabKit';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const deploy = (revision: number, status: string, extra: Record<string, unknown> = {}) => ({
  id: `d${revision}`, appId: 'api', projectId: 'p1', revision, image: `ghcr.io/me/api:${revision}`, status, createdBy: 'admin', createdAt: '2026-10-01T00:00:00Z', ...extra,
});

beforeEach(() => {
  setupApi();
  world.deploys = [deploy(3, 'failed', { failureReason: 'ImagePullBackOff', source: 'api', createdBy: 'ci' }), deploy(2, 'succeeded'), deploy(1, 'succeeded')];
});

describe('app Deploys tab', () => {
  test('the panel has the canvas tabs: Deploys, Variables, Metrics, Logs, Settings', async () => {
    renderApp('deploys');
    await screen.findByRole('table');
    const labels = screen.getAllByRole('tab').map((t) => t.textContent);
    expect(labels).toEqual(['Deploys', 'Variables', 'Metrics', 'Logs', 'Settings']);
  });

  test('lists each deploy with status, image, who and the action the canvas shows', async () => {
    renderApp('deploys');
    const table = await screen.findByRole('table');
    await screen.findByRole('button', { name: 'Deploy' });
    expect(within(table).getAllByRole('columnheader').map((h) => h.textContent)).toEqual(['Status', 'Image', 'Who', 'When', '']);
    const rows = within(table).getAllByRole('row').slice(1);
    expect(rows).toHaveLength(3);
    expect(within(rows[0]).getByText('Failed')).toBeInTheDocument();
    expect(within(rows[0]).getByText('ci (CI)')).toBeInTheDocument();
    expect(within(rows[0]).getByRole('button', { name: /Retry/ })).toBeInTheDocument();
    expect(within(rows[1]).getByText('Live')).toBeInTheDocument();
    expect(within(rows[1]).getByRole('button', { name: /Redeploy/ })).toBeInTheDocument();
    expect(within(rows[2]).getByRole('button', { name: /Roll back/ })).toBeInTheDocument();
  });

  test('Roll back asks first, then redeploys that deploy', async () => {
    renderApp('deploys');
    await userEvent.click(await screen.findByRole('button', { name: 'Roll back revision 1' }));
    expect(api.post).not.toHaveBeenCalled();
    expect(within(screen.getByRole('dialog')).getByText(/Variables are not rolled back/i)).toBeInTheDocument();
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Roll back' }));
    expect(api.post).toHaveBeenCalledWith('/projects/p1/apps/api/deploys/d1/redeploy');
  });

  test('cancelling the confirmation sends nothing', async () => {
    renderApp('deploys');
    await userEvent.click(await screen.findByRole('button', { name: 'Roll back revision 1' }));
    await userEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(api.post).not.toHaveBeenCalled();
  });

  test('a refused redeploy shows the server reason', async () => {
    vi.mocked(api.post).mockRejectedValueOnce({ response: { status: 409, data: { error: 'that image was removed from the registry' } } } as never);
    renderApp('deploys');
    await userEvent.click(await screen.findByRole('button', { name: 'Retry revision 3' }));
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Retry' }));
    expect(await screen.findByText('that image was removed from the registry')).toBeInTheDocument();
  });

  test('Deploy starts a deploy of the app as it is', async () => {
    renderApp('deploys');
    await userEvent.click(await screen.findByRole('button', { name: 'Deploy' }));
    expect(api.post).toHaveBeenCalledWith('/projects/p1/apps/api/deploy');
  });

  test('an app the platform stopped says why, that the last deploy is kept, and offers Start app', async () => {
    world.app = { ...world.app, status: 'PAUSED', suspension: { kind: 'idle', reason: 'the project was idle', restarts: 0, windowMinutes: 0, at: '2026-10-01T00:00:00Z' } };
    renderApp('deploys');
    expect(await screen.findByText(/stopped automatically: the project was idle/i)).toBeInTheDocument();
    expect(screen.getByText(/last successful deploy is kept/i)).toBeInTheDocument();
    await userEvent.click(await screen.findByRole('button', { name: 'Start app' }));
    expect(api.post).toHaveBeenCalledWith('/projects/p1/apps/api/resume', undefined, expect.anything());
  });

  test('the rollback note says variables stay as they are now', async () => {
    renderApp('deploys');
    expect(await screen.findByText(/Rollback redeploys an older image with the variables as they are now/)).toBeInTheDocument();
  });

  test('a viewer sees the history and no deploy controls', async () => {
    world.role = 'viewer';
    renderApp('deploys');
    await screen.findByRole('table');
    await screen.findByTestId('app-readonly');
    expect(screen.queryByRole('button', { name: 'Deploy' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /Roll back/ })).not.toBeInTheDocument();
  });
});

describe('live state agrees with the panel badge', () => {
  test('a failed newest deploy with an earlier one still serving reads as live on the previous version', async () => {
    renderApp('deploys');
    expect(await screen.findByText('Live state: Last deploy failed · live on previous')).toBeInTheDocument();
  });
});
