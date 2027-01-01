import { beforeEach, describe, expect, test, vi } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { api } from '../../../../api/client';
import { RERUN_NOTE, rerunText } from '../../../containers/pipelineCopy';
import { renderApp, route, setupApi, world } from './appTabKit';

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
    expect(within(rows[0]).getByText('Another account (CI)')).toBeInTheDocument();
    expect(within(rows[0]).getByRole('button', { name: /Retry/ })).toBeInTheDocument();
    expect(within(rows[1]).getByText('Live')).toBeInTheDocument();
    expect(within(rows[1]).getByRole('button', { name: /Redeploy/ })).toBeInTheDocument();
    expect(within(rows[2]).getByRole('button', { name: /Roll back/ })).toBeInTheDocument();
  });

  test('Roll back asks first, then redeploys that deploy', async () => {
    renderApp('deploys');
    await userEvent.click(await screen.findByRole('button', { name: 'Roll back revision 1' }));
    expect(api.post).not.toHaveBeenCalled();
    expect(screen.getByRole('dialog')).toHaveTextContent(rerunText(1));
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Roll back' }));
    expect(api.post).toHaveBeenCalledWith('/projects/p1/apps/api/deploys/d1/redeploy');
  });

  test('a deploy the pause ended is called so, and can be asked for again', async () => {
    world.deploys = [deploy(2, 'aborted', { spec: { endedBy: 'pause' } }), deploy(1, 'succeeded')];
    renderApp('deploys');
    const again = await screen.findByRole('button', { name: 'Deploy it now' });
    expect(screen.getByTestId('paused-deploy-note')).toHaveTextContent('Revision 2 was not fully deployed, because the app was paused. Deploy it now');
    const rows = within(screen.getByRole('table')).getAllByRole('row').slice(1);
    expect(within(rows[0]).getByText('Stopped: the app was paused')).toBeInTheDocument();
    expect(within(rows[1]).getByText('Live')).toBeInTheDocument();
    await userEvent.click(again);
    expect(api.post).toHaveBeenCalledWith('/projects/p1/apps/api/deploys/d2/redeploy');
  });

  test('an aborted canary is still called a canary', async () => {
    world.deploys = [deploy(2, 'aborted'), deploy(1, 'succeeded')];
    renderApp('deploys');
    expect(await screen.findByText('Canary aborted')).toBeInTheDocument();
    expect(screen.queryByTestId('paused-deploy-note')).toBeNull();
  });

  test('while a deploy runs, Deploy stays open and says what it does to that one', async () => {
    world.deploys = [deploy(2, 'rolling'), deploy(1, 'succeeded')];
    renderApp('deploys');
    const button = await screen.findByRole('button', { name: 'Deploy' });
    expect(screen.getByTestId('replaces-note')).toHaveTextContent('Revision 2 is still being deployed. If you deploy now, a new deploy with the settings as they are saved replaces it.');
    expect(button).toBeEnabled();
    await userEvent.click(button);
    expect(api.post).toHaveBeenCalledWith('/projects/p1/apps/api/deploy');
  });

  test('a deploy that runs behind a refused one is followed until it is live', async () => {
    const refused = deploy(3, 'failed', { failureReason: 'no room', finishedAt: '2026-10-01T00:01:00Z' });
    world.deploys = [refused, deploy(2, 'rolling'), deploy(1, 'succeeded', { finishedAt: '2026-09-01T00:00:00Z' })];
    renderApp('deploys');
    await waitFor(() => expect(screen.getByTestId('app-live-state')).toHaveTextContent('Live state: Deploying'));
    world.deploys = [refused, deploy(2, 'succeeded', { finishedAt: '2026-10-01T00:05:00Z' }), deploy(1, 'succeeded', { finishedAt: '2026-09-01T00:00:00Z' })];
    await waitFor(() => expect(screen.getByTestId('app-live-state')).toHaveTextContent('Live state: Running'), { timeout: 6000 });
    expect(screen.queryByTestId('replaces-note')).toBeNull();
  }, 10_000);

  test('Pause appears by itself when the first deploy has finished', async () => {
    world.app = { ...world.app, status: 'CREATED' };
    world.deploys = [deploy(1, 'rolling')];
    renderApp('deploys');
    await screen.findByTestId('app-live-state');
    expect(screen.queryByTestId('pause-button')).not.toBeInTheDocument();
    world.app = { ...world.app, status: 'ACTIVE' };
    world.deploys = [deploy(1, 'succeeded')];
    expect(await screen.findByTestId('pause-button', {}, { timeout: 5000 })).toBeInTheDocument();
  }, 10_000);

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

  test.each([['Retry', 3], ['Redeploy', 2], ['Roll back', 1]])('%s says which variables it runs with', async (label, revision) => {
    renderApp('deploys');
    await userEvent.click(await screen.findByRole('button', { name: `${label} revision ${revision}` }));
    expect(screen.getByRole('dialog')).toHaveTextContent(rerunText(revision));
  });

  test('the note under the table says the same, and how to use the current variables', async () => {
    renderApp('deploys');
    expect(await screen.findByText((text) => text.includes(RERUN_NOTE))).toBeInTheDocument();
  });

  test('the shared sentence says what keeps its old value and what does not', () => {
    expect(rerunText(2)).toBe('Runs revision 2 again with the variables it had. Secret variables and references use their current value. To use the current variables, use Deploy.');
    expect(RERUN_NOTE).toContain('Secret variables and references use their current value.');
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

describe('why the app is stopped', () => {
  const stopped = (kind: string, reason: string) => ({ ...world.app, status: 'PAUSED', suspension: { kind, reason, restarts: 0, windowMinutes: 0, at: '2026-10-01T00:00:00Z' } });

  test('a crash loop is an alert that says it can be started again', async () => {
    world.app = stopped('crash-loop', 'kept crashing (11 restarts in the last hour)');
    renderApp('deploys');
    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent('kept crashing (11 restarts in the last hour)');
    expect(alert).toHaveTextContent(/fix the cause|start it again/i);
    expect(await screen.findByRole('button', { name: 'Start app' })).toBeEnabled();
  });

  test('code loaded from outside the image offers no Start, because the server refuses it, and does not say nothing is lost', async () => {
    world.app = stopped('env-code', 'its settings load code from outside its image (NODE_OPTIONS)');
    renderApp('deploys');
    expect(await screen.findByTestId('env-code-notice')).toBeInTheDocument();
    await screen.findByTestId('app-live-state');
    expect(screen.queryByRole('button', { name: 'Start app' })).not.toBeInTheDocument();
    expect(screen.queryByText(/Nothing is lost/)).not.toBeInTheDocument();
  });

  test('another kind keeps the plain message and is not an alert', async () => {
    world.app = stopped('idle', 'the project was idle');
    renderApp('deploys');
    expect(await screen.findByText(/stopped automatically: the project was idle/i)).toBeInTheDocument();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
  });
});

describe('who deployed', () => {
  const ID = '4a387d4644aec2c9921250fd6d63b6c9';
  beforeEach(() => { world.deploys = [deploy(1, 'succeeded', { createdBy: ID })]; });
  const members = (role: string) => {
    vi.mocked(api.get).mockImplementation(((url: string) => {
      if (url === '/orgs') return Promise.resolve({ data: role ? [{ id: 'org-1', name: 'Acme', role }] : [] });
      if (url === '/orgs/org-1/members') return Promise.resolve({ data: [{ userId: ID, username: 'mai' }] });
      return route(url);
    }) as never);
  };

  test('a member of the organization reads the name from its member list', async () => {
    members('viewer');
    renderApp('deploys');
    expect(await screen.findByRole('cell', { name: 'mai' })).toBeInTheDocument();
    expect(screen.queryByText(ID)).not.toBeInTheDocument();
  });

  test('someone outside the organization never asks for its members and is shown no name', async () => {
    members('');
    renderApp('deploys');
    expect(await screen.findByRole('cell', { name: 'Another account' })).toBeInTheDocument();
    expect(vi.mocked(api.get).mock.calls.map(([url]) => url)).not.toContain('/orgs/org-1/members');
    expect(screen.queryByText(ID)).not.toBeInTheDocument();
  });

  test('your own deploy carries your own name', async () => {
    members('');
    world.deploys = [deploy(1, 'succeeded', { createdBy: '1' })];
    renderApp('deploys');
    expect(await screen.findByRole('cell', { name: 'u' })).toBeInTheDocument();
  });
});
