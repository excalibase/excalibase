import { beforeEach, describe, expect, test, vi } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { api } from '../../../../api/client';
import { DbOverviewTab } from '../../../services/v2/DbOverviewTab';
import { database, plane, renderTab, resetPlane } from '../../../services/v2/dbTabTestKit';
import { LifecycleCard } from './LifecycleCard';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), patch: vi.fn(), delete: vi.fn(), put: vi.fn() } }));

const reference = (sourceName: string) => [{ name: 'DB', kind: 'reference', reference: { sourceKind: 'database', sourceName, variable: 'DATABASE_URL' } }];
const app = (id: string, extra: Record<string, unknown> = {}) => ({ id, projectId: 'p1', name: id, image: 'x', env: reference('app'), port: 80, replicas: 1, tier: 'FREE', status: 'ACTIVE', version: 1, ...extra });
const service = (id: string, name: string, status = 'ACTIVE') => ({ kind: 'database', id, name, status });
const project = (services: unknown[]) => [{ id: 'prj-1', orgId: 'org-1', name: 'shop', status: 'ACTIVE', namespace: 'ns', createdAt: '2026-09-27T01:00:00Z', services }];
const APPS = '/projects/p1/apps/';
const WILL_FAIL = 'These apps use it and will fail until you resume';
const KEEPS_RUNNING = 'These apps have no variable from it';

const main = database({ databaseName: 'app' });
const second = database({ projectId: 'p2', databaseName: 'stats' });

beforeEach(() => {
  resetPlane();
  plane.config = { appHosting: true };
  plane.routes['/projects'] = project([service('p1', 'main')]);
  plane.routes['/provision'] = [main];
  plane.routes['/provision/p1'] = main;
  plane.routes['/provision/p2'] = second;
  plane.routes[APPS] = [];
  plane.routes['/projects/p2/apps/'] = [];
});

const ask = async (of = main) => {
  renderTab(<LifecycleCard project={of} />);
  const button = await screen.findByRole('button', { name: 'Pause database' });
  await waitFor(() => expect(button).toBeEnabled());
  await userEvent.click(button);
  return screen.findByRole('dialog', { name: 'Pause this database?' });
};
const named = (dialog: HTMLElement, list: string) => within(within(dialog).getByRole('list', { name: list })).getAllByRole('link').map((link) => link.textContent);

describe('pausing the database from Settings', () => {
  test('it asks first, and a cancel sends nothing', async () => {
    const dialog = await ask();
    expect(api.post).not.toHaveBeenCalled();
    expect(within(dialog).getByRole('button', { name: 'Cancel' })).toHaveFocus();
    await userEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }));
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Pause database' })).toHaveFocus();
    expect(api.post).not.toHaveBeenCalled();
  });

  test('two quick confirms pause once', async () => {
    const dialog = await ask();
    await userEvent.dblClick(within(dialog).getByRole('button', { name: 'Yes, pause' }));
    expect(api.post).toHaveBeenCalledTimes(1);
    expect(api.post).toHaveBeenCalledWith('/provision/p1/pause', { reason: 'manual' }, expect.anything());
  });

  test('the card says what goes down, what stays and what still counts, in the words of the database panel', async () => {
    const words = () => ['What goes down', 'What stays', 'What still counts in your usage']
      .map((name) => within(screen.getByRole('list', { name })).getAllByRole('listitem').map((item) => item.textContent));
    const settings = renderTab(<LifecycleCard project={main} />);
    const said = words();
    settings.unmount();
    renderTab(<DbOverviewTab project={main} />);
    expect(words()).toEqual(said);
    expect(said[2]).toEqual(["The database's disk", 'Running apps, until you pause each one', 'The functions runtime, if the project has one']);
  });

  test('a member without the right cannot open the question and is told why', async () => {
    plane.role = 'developer';
    renderTab(<LifecycleCard project={main} />);
    expect(await screen.findByText(/admin/i)).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Pause database' }));
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });
});

describe('the running apps in the question', () => {
  test('with no app it says so, without advice about apps', async () => {
    const dialog = await ask();
    expect(await within(dialog).findByText('No app of this project is running.')).toBeInTheDocument();
    expect(dialog).not.toHaveTextContent('Best order');
  });

  test('one app that uses the database is named, leads to its own pause, and the order is given', async () => {
    plane.routes[APPS] = [app('web')];
    const dialog = await ask();
    expect(await within(dialog).findByRole('link', { name: 'web' })).toHaveAttribute('href', '/project/p1?service=app:web');
    expect(named(dialog, WILL_FAIL)).toEqual(['web']);
    expect(dialog).toHaveTextContent('Best order: pause the apps that use it first, then the database.');
    expect(dialog).toHaveTextContent('resume the database first, then start the apps');
    expect(dialog).toHaveTextContent('each one counts in your usage until you pause it');
  });

  test('many apps: every running one is named, a paused, a never deployed and an empty one are not', async () => {
    const many = Array.from({ length: 12 }, (_, i) => app(`web-${i}`));
    plane.routes[APPS] = [...many, app('idle', { status: 'PAUSED' }), app('fresh', { status: 'PROVISIONING' }), app('none', { replicas: 0 })];
    const dialog = await ask();
    await within(dialog).findByRole('link', { name: 'web-0' });
    expect(named(dialog, WILL_FAIL)).toEqual(many.map(({ name }) => name));
    expect(within(dialog).queryByText(/idle|fresh|none/)).not.toBeInTheDocument();
  });

  test('an app that does not use the database is named apart and gets no advice to pause it first', async () => {
    plane.routes[APPS] = [app('blog', { env: [{ name: 'LOG', kind: 'literal', value: 'x' }] })];
    const dialog = await ask();
    await within(dialog).findByRole('link', { name: 'blog' });
    expect(named(dialog, KEEPS_RUNNING)).toEqual(['blog']);
    expect(dialog).toHaveTextContent('They keep working unless they use its API, or its address was typed in by hand.');
    expect(within(dialog).queryByRole('list', { name: WILL_FAIL })).not.toBeInTheDocument();
    expect(dialog).not.toHaveTextContent('Best order');
    expect(dialog).toHaveTextContent('each one counts in your usage until you pause it');
  });

  test('of two databases only the apps of the paused one fail, and the other keeps running', async () => {
    plane.routes['/projects'] = project([service('p1', 'main'), service('p2', 'reports')]);
    plane.routes['/provision'] = [main, second];
    plane.routes[APPS] = [app('web'), app('charts', { env: reference('stats') })];
    const dialog = await ask(second);
    expect(await within(dialog).findByText(/Only the database reports is paused/)).toBeInTheDocument();
    expect(named(dialog, WILL_FAIL)).toEqual(['charts']);
    expect(named(dialog, KEEPS_RUNNING)).toEqual(['web']);
  });

  test.each([['the apps', APPS], ['the projects', '/projects']])('when %s cannot be read it says so, claims no number and still pauses', async (_, failing) => {
    plane.failing.add(failing);
    const dialog = await ask();
    expect(await within(dialog).findByText(/could not be read just now/)).toBeInTheDocument();
    expect(dialog).not.toHaveTextContent('No app of this project');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Yes, pause' }));
    expect(api.post).toHaveBeenCalledWith('/provision/p1/pause', { reason: 'manual' }, expect.anything());
  });

  test('a list of apps that never answers does not hold the pause back', async () => {
    const answered = vi.mocked(api.get).getMockImplementation()!;
    vi.mocked(api.get).mockImplementation(((url: string) => (url === APPS ? new Promise(() => undefined) : answered(url))) as never);
    const dialog = await ask();
    expect(await within(dialog).findByText('Looking up the running apps…')).toBeInTheDocument();
    await userEvent.click(within(dialog).getByRole('button', { name: 'Yes, pause' }));
    expect(api.post).toHaveBeenCalledWith('/provision/p1/pause', { reason: 'manual' }, expect.anything());
  });

  test('pausing a read replica does not say that the apps of its database fail', async () => {
    const replica = database({ projectId: 'p3', databaseName: 'app', kind: 'READ_REPLICA' });
    plane.routes['/projects'] = project([service('p1', 'main'), service('p3', 'main copy')]);
    plane.routes['/provision'] = [main, replica];
    plane.routes['/provision/p3'] = replica;
    plane.routes[APPS] = [app('web')];
    const dialog = await ask(replica);
    await within(dialog).findByRole('link', { name: 'web' });
    expect(named(dialog, KEEPS_RUNNING)).toEqual(['web']);
    expect(within(dialog).queryByRole('list', { name: WILL_FAIL })).not.toBeInTheDocument();
  });

  test('of two databases, when they cannot be told apart, no app is called safe', async () => {
    plane.routes['/projects'] = project([service('p1', 'main'), service('p2', 'reports')]);
    plane.failing.add('/provision');
    plane.routes[APPS] = [app('web')];
    const dialog = await ask();
    expect(await within(dialog).findByText(/could not be read just now/)).toBeInTheDocument();
    expect(within(dialog).queryByRole('link')).not.toBeInTheDocument();
  });

  test('the database panel asks the same question', async () => {
    plane.routes[APPS] = [app('web')];
    renderTab(<DbOverviewTab project={main} />);
    const button = screen.getByRole('button', { name: 'Pause database' });
    await waitFor(() => expect(button).toBeEnabled());
    await userEvent.click(button);
    expect(await screen.findByRole('link', { name: 'web' })).toBeInTheDocument();
  });
});
