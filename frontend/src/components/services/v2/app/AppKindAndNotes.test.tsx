import { beforeEach, describe, expect, test, vi } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { api } from '../../../../api/client';
import { renderApp, renderNode, setupApi, world } from './appTabKit';
import { AppStep } from '../add/AppStep';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));
const deploy = (revision: number, status: string) => ({ id: `d${revision}`, appId: 'api', projectId: 'p1', revision, image: `ghcr.io/me/api:${revision}`, status, createdBy: 'admin', createdAt: '2026-10-01T00:00:00Z' });
beforeEach(() => { setupApi(); world.deploys = [deploy(2, 'succeeded'), deploy(1, 'succeeded')]; });
const RUNNING = "Running means that the live version answered on its port when it was deployed. Your pages are not checked. If they show an error, read the app's logs. To have a page checked, set a health check path in Settings and deploy again.";
const NOTE = 'The settings still name another image.';

describe('what an app page says about a version that runs', () => {
  test('Running says what was checked', async () => {
    world.app = { ...world.app, healthCheckPath: '' };
    renderApp('deploys');
    expect(await screen.findByText(RUNNING)).toBeInTheDocument();
    expect(screen.getByText(/Live state: Running/)).toBeInTheDocument();
  });
  test('honest: an app with a health check path reads nothing new', async () => {
    world.app = { ...world.app, healthCheckPath: '/healthz' };
    renderApp('deploys');
    expect(await screen.findByText(/Live state: Running/)).toBeInTheDocument();
    expect(screen.queryByText(/Running means/)).toBeNull();
  });
  test('honest: an internal service has no pages and reads nothing of them', async () => {
    world.app = { ...world.app, healthCheckPath: '', internal: true, port: 0 };
    renderApp('deploys');
    expect(await screen.findByText(/Live state: Running/)).toBeInTheDocument();
    expect(screen.queryByText(/Running means/)).toBeNull();
  });
  test('the note of a roll back is on the page when it is opened again', async () => {
    world.deploys = [{ ...deploy(3, 'succeeded'), redeployOf: 'd1', settingsNote: NOTE } as never, ...world.deploys];
    renderApp('deploys');
    expect(await screen.findByText(NOTE)).toBeInTheDocument();
  });
  test('while the earlier version is being put back, the answer to the click says it', async () => {
    vi.mocked(api.post).mockImplementation((async () => {
      const back = { ...deploy(3, 'rolling'), redeployOf: 'd1' };
      world.deploys = [back as never, ...world.deploys];
      return { data: { ...back, settingsNote: NOTE } };
    }) as never);
    renderApp('deploys');
    await userEvent.click(await screen.findByRole('button', { name: 'Roll back revision 1' }));
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Roll back' }));
    expect(await screen.findByText(NOTE)).toBeInTheDocument();
  });
  test('honest: no note, no box', async () => {
    renderApp('deploys');
    await screen.findByRole('table');
    expect(screen.queryByTestId('settings-note')).toBeNull();
  });
});

describe('the kind of an app', () => {
  test('the settings can make the app an internal service', async () => {
    renderApp('settings');
    const f = await screen.findByRole('form', { name: 'App settings' });
    await userEvent.click(within(f).getByLabelText(/Internal service/));
    expect(within(f).queryByLabelText('Port the app listens on')).toBeNull();
    await userEvent.type(within(f).getByLabelText('Internal TCP ports'), '6379');
    await userEvent.click(within(f).getByRole('button', { name: 'Save changes' }));
    await waitFor(() => expect(api.patch).toHaveBeenCalled());
    expect(vi.mocked(api.patch).mock.calls[0][1]).toMatchObject({ internal: true, port: 0, internalPorts: [{ port: 6379, protocol: 'TCP' }], healthCheckPath: '' });
  });
  test('a Viewer sees the kind and cannot change it', async () => {
    world.role = 'viewer' as never;
    renderApp('settings');
    const f = await screen.findByRole('form', { name: 'App settings' });
    expect(within(f).getByLabelText(/Internal service/)).toBeDisabled();
  });
  test('a new app can be an internal service, with an empty word in its command', async () => {
    renderNode(<AppStep projectId="p1" name="cache" onBack={vi.fn()} onCancel={vi.fn()} onCreated={vi.fn()} onPartial={vi.fn()} onDeployFailed={vi.fn()} />);
    await userEvent.type(screen.getByLabelText('Image'), 'redis:7.4');
    await userEvent.click(screen.getByLabelText(/Internal service/));
    expect(screen.queryByText(/gets an address on the platform/)).toBeNull();
    await userEvent.type(screen.getByLabelText('Internal TCP ports'), '6379');
    await userEvent.type(screen.getByLabelText(/Start command/), 'redis-server --save ""');
    await userEvent.click(screen.getByRole('button', { name: 'Deploy app' }));
    await waitFor(() => expect(api.post).toHaveBeenCalled());
    expect(vi.mocked(api.post).mock.calls[0][1]).toMatchObject({ internal: true, port: 0, internalPorts: [{ port: 6379, protocol: 'TCP' }], args: ['redis-server', '--save', ''] });
  });
});
