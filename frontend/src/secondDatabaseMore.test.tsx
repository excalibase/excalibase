import { beforeEach, describe, expect, test, vi } from 'vitest';
import { act, cleanup, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { api } from './api/client';
import { database, plane, renderTab, resetPlane } from './components/services/v2/dbTabTestKit';
import { LifecycleCard } from './components/project/v2/settings/LifecycleCard';
import { DeleteDatabaseModal } from './components/containers/DeleteDatabaseModal';
import { AppPanel } from './components/services/v2/AppPanel';
import { AppStep } from './components/services/v2/add/AppStep';
import { useVariableDrafts } from './components/services/v2/app/variableDrafts';
vi.mock('./api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), patch: vi.fn(), delete: vi.fn(), put: vi.fn() } }));
const ref = (sourceName: string, name = 'DATABASE_URL') => ({ name, kind: 'reference', reference: { sourceKind: 'database', sourceName, variable: 'DATABASE_URL' } });
const app = (id: string, projectId: string, env: unknown[]) => ({ id, projectId, name: id, image: 'x:1', env, port: 80, replicas: 1, tier: 'FREE', status: 'ACTIVE', version: 1 });
const svc = (id: string, name: string, status = 'ACTIVE') => ({ kind: 'database', id, name, status });
const A1 = '/projects/p1/apps/', A2 = '/projects/p2/apps/';
const main = database({ databaseName: 'app' });
const second = database({ projectId: 'p2', databaseName: 'stats' });
const FAIL = 'These apps use it and will fail until you resume', KEEP = 'These apps have no variable from it';
function two(a = main, b = second, sa = 'ACTIVE') {
  plane.routes['/projects'] = [{ id: 'prj-1', orgId: 'org-1', name: 'shop', status: 'ACTIVE', namespace: 'ns', createdAt: '2026-09-27T01:00:00Z', services: [svc('p1', 'main', sa), svc('p2', 'umamidb')] }];
  plane.routes['/provision'] = [a, b]; plane.routes['/provision/p1'] = a; plane.routes['/provision/p2'] = b;
}
beforeEach(() => {
  cleanup(); useVariableDrafts.setState({ typed: {} }); resetPlane(); plane.config = { appHosting: true }; two();
  plane.routes[A1] = [app('web', 'p1', [ref('app')])]; plane.routes[A2] = [app('umami', 'p2', [ref('stats')])];
  vi.mocked(api.patch).mockImplementation(((_: string, body: object) => Promise.resolve({ data: body })) as never);
});
const ask = async (of: ReturnType<typeof database>) => {
  renderTab(<LifecycleCard project={of} />);
  const b = await screen.findByRole('button', { name: 'Pause database' });
  await waitFor(() => expect(b).toBeEnabled()); await userEvent.click(b);
  return screen.findByRole('dialog', { name: 'Pause this database?' });
};
const names = (d: HTMLElement, l: string) => { const x = within(d).queryByRole('list', { name: l }); return x ? within(x).getAllByRole('link').map((e) => e.textContent) : []; };
const settled = (d: HTMLElement) => waitFor(() => expect(within(d).queryByText('Looking up the running apps…')).toBeNull());
const panel = (tab: string, project = 'p1', id = 'web') => renderTab(<AppPanel projectId={project} appId={id} tab={tab} onTab={vi.fn()} onClose={vi.fn()} />);
const openApp = (env: unknown[] = [ref('app')]) => { plane.routes['/projects/p1/apps/web'] = app('web', 'p1', env); plane.routes['/projects/p1/apps/blog'] = { ...app('blog', 'p1', []) }; plane.routes['/projects/p1/apps/web/deploys*'] = []; plane.routes['/projects/p1/apps/blog/deploys*'] = []; };
const form = () => screen.findByRole('form', { name: 'Add a variable' });
  const step = () => renderTab(<AppStep projectId="p1" name="umami" databaseName="app" onBack={vi.fn()} onCancel={vi.fn()} onCreated={vi.fn()} onPartial={vi.fn()} onDeployFailed={vi.fn()} />);

const projectOf = (services: unknown[]) => [{ id: 'prj-1', orgId: 'org-1', name: 's', status: 'ACTIVE', namespace: 'ns', createdAt: '2026-09-27T01:00:00Z', services }];
const offered = (label: string) => within(screen.getByLabelText(label)).getAllByRole('option').map((o) => o.textContent);
const wait = (ms = 250) => act(async () => { await new Promise((r) => setTimeout(r, ms)); });
describe('an app on the second database, more ways', () => {
  test('R2 own database still built and unnamed, two others ready: no nameless choice', async () => {
    const own = database({ status: 'PROVISIONING' }); const third = database({ projectId: 'p3', databaseName: 'third' });
    plane.routes['/projects'] = projectOf([svc('p1', 'main', 'PROVISIONING'), svc('p2', 'umamidb'), svc('p3', 'third')]); plane.routes['/provision'] = [own, second, third]; plane.routes['/provision/p1'] = own;
    renderTab(<AppStep projectId="p1" name="umami" onBack={vi.fn()} onCancel={vi.fn()} onCreated={vi.fn()} onPartial={vi.fn()} onDeployFailed={vi.fn()} />); await wait();
    expect(offered('Reference').filter((o) => /^ *›/.test(o ?? ''))).toEqual([]);
  });
  test('R4 a second database that is being deleted is not offered', async () => {
    plane.routes['/projects'] = projectOf([svc('p1', 'main'), svc('p2', 'umamidb', 'PENDING_DELETION')]); step(); await wait();
    expect(offered('Reference').some((o) => /stats/.test(o ?? ''))).toBe(false);
  });
  test('R4b an app that already reads a database being deleted keeps it', async () => {
    plane.routes['/projects'] = projectOf([svc('p1', 'main'), svc('p2', 'umamidb', 'PENDING_DELETION')]); openApp([ref('stats')]); panel('variables'); await userEvent.click(await screen.findByRole('button', { name: 'Edit DATABASE_URL' })); await wait();
    expect(screen.getByLabelText('Reference a database variable')).toHaveDisplayValue('stats → DATABASE_URL'); await userEvent.click(screen.getByRole('button', { name: 'Save variable' })); await waitFor(() => expect(api.patch).toHaveBeenCalled()); expect((vi.mocked(api.patch).mock.calls[0][1] as { env: unknown[] }).env).toEqual([ref('stats')]);
  });
  test('R5 honest: one database and its read replica reads as one', async () => {
    const rep = database({ projectId: 'p2', databaseName: 'app', kind: 'READ_REPLICA' } as never);
    plane.routes['/projects'] = projectOf([svc('p1', 'main'), svc('p2', 'main-replica')]); plane.routes['/provision'] = [main, rep]; plane.failing.add(A2);
    const u = step(); await wait(); expect(offered('Reference')).toContain('Database › DATABASE_URL'); expect(offered('Reference').filter((o) => /DATABASE_URL/.test(o ?? '')).length).toBe(1); u.unmount();
    const d2 = await ask(main); await settled(d2); expect(names(d2, FAIL)).toEqual(['web']); expect(d2).not.toHaveTextContent('until its next deploy');
  });
  test('R7 one database left, app refers to it by id: edit and save keep the id', async () => {
    plane.routes['/projects'] = projectOf([svc('p1', 'main')]); openApp([ref('p1')]); panel('variables'); await userEvent.click(await screen.findByRole('button', { name: 'Edit DATABASE_URL' })); await wait();
    await userEvent.click(await screen.findByRole('button', { name: 'Save variable' })); await waitFor(() => expect(api.patch).toHaveBeenCalled()); expect((vi.mocked(api.patch).mock.calls[0][1] as { env: unknown[] }).env).toEqual([ref('p1')]);
  });
  test('R8 delete dialog of the second names an app of the first that reads it', async () => {
    plane.routes[A1] = [app('web', 'p1', [ref('app'), ref('stats', 'S')])]; plane.routes[A2] = [];
    renderTab(<DeleteDatabaseModal open project={second} legacyMessage="x" onClose={vi.fn()} onConfirm={vi.fn()} loading={false} />); expect(await screen.findByText(/These apps read it and lose it: web\./)).toBeInTheDocument();
  });
  test('R9 second database renamed for people, reference by its inner name still counts', async () => {
    plane.routes['/projects'] = projectOf([svc('p1', 'main'), svc('p2', 'analytics')]); const d = await ask(second); await settled(d); expect(names(d, FAIL)).toEqual(['umami']); expect(d).toHaveTextContent('analytics');
  });
  test('R10 second paused already: pausing the first still names its apps', async () => {
    two(main, { ...second, status: 'PAUSED' }); const d = await ask(main); await settled(d); expect(names(d, FAIL)).toEqual(['web']); expect(names(d, KEEP)).toEqual(['umami']);
  });
  test('R11 a second database whose restore stopped can still be deleted', async () => {
    const stuck = { ...second, status: 'RESTORING' }; two(main, stuck); plane.routes['/projects'] = projectOf([svc('p1', 'main'), svc('p2', 'umamidb', 'RESTORING')]); plane.failing.add(A2);
    renderTab(<DeleteDatabaseModal open project={stuck} legacyMessage="x" onClose={vi.fn()} onConfirm={vi.fn()} loading={false} />);
    await waitFor(() => expect(screen.getByRole('dialog')).not.toHaveTextContent('Reading the project'), { timeout: 4000 }); expect(screen.getByRole('dialog')).toHaveTextContent(/This permanently deletes the database umamidb|This stops the database umamidb/); expect(screen.getByRole('dialog')).toHaveTextContent('Apps added from the page of umamidb could not be listed');
  });
  test('R12 the first database is paused while the second is being restored: says the list is not whole, pause works', async () => {
    two(main, { ...second, status: 'RESTORING' }); plane.routes['/projects'] = projectOf([svc('p1', 'main'), svc('p2', 'umamidb', 'RESTORING')]); plane.failing.add(A2); const d = await ask(main); await wait();
    expect(d).toHaveTextContent('could not be read just now'); await userEvent.click(within(d).getByRole('button', { name: 'Yes, pause' })); expect(api.post).toHaveBeenCalled();
  });
  test('R13 a person with rights on the first database only can still delete it, and reads what is not known', async () => {
    const was = vi.mocked(api.get).getMockImplementation()!; vi.mocked(api.get).mockImplementation(((u: string) => (u === A2 ? Promise.reject(Object.assign(new Error('x'), { response: { status: 403, data: { error: 'not found' } } })) : was(u))) as never);
    renderTab(<DeleteDatabaseModal open project={main} legacyMessage="x" onClose={vi.fn()} onConfirm={vi.fn()} loading={false} />);
    expect(await screen.findByText(/These apps read it and lose it: web\. Apps added from the page of umamidb could not be listed/, {}, { timeout: 4000 })).toBeInTheDocument();
  });
});
describe.each([
  { count: 'one database', project: 'p1', own: 'app' },
  { count: 'two databases, the app on the second', project: 'p2', own: 'stats' },
])('added and the tab left before the answer: $count', ({ project, own }) => {
  beforeEach(() => {
    if (project === 'p1') plane.routes['/projects'] = projectOf([svc('p1', 'main')]);
    plane.routes[`/projects/${project}/apps/web`] = app('web', project, [ref(own)]);
    plane.routes[`/projects/${project}/apps/web/deploys*`] = [];
  });
  const shown = (tab: string) => renderTab(<AppPanel projectId={project} appId="web" tab={tab} onTab={vi.fn()} onClose={vi.fn()} />);
  test('R1 added, tab left before the answer, answer good: no note, empty form', async () => {
    let go: () => void = () => undefined;
    vi.mocked(api.patch).mockImplementation(((_: string, body: object) => new Promise((r) => { go = () => r({ data: { ...app('web', project, []), ...body } }); })) as never);
    const v = shown('variables'); const f = await form(); await userEvent.type(within(f).getByLabelText('Name'), 'LOG'); await userEvent.type(within(f).getByLabelText('Value'), 'x');
    await userEvent.click(within(f).getByRole('button', { name: 'Add variable' })); await waitFor(() => expect(api.patch).toHaveBeenCalled());
    v.unmount(); go(); await wait(); const o = shown('deploys'); await wait(); expect(screen.queryByText(/not added yet/)).toBeNull(); o.unmount();
    shown('variables'); expect(within(await form()).getByLabelText('Name')).toHaveValue('');
  });
  test('R1b added, tab left, answer refused: the text is still there', async () => {
    let no: () => void = () => undefined;
    vi.mocked(api.patch).mockImplementation((() => new Promise((_, r) => { no = () => r(new Error('no')); })) as never);
    const v = shown('variables'); const f = await form(); await userEvent.type(within(f).getByLabelText('Name'), 'LOG'); await userEvent.type(within(f).getByLabelText('Value'), 'x');
    await userEvent.click(within(f).getByRole('button', { name: 'Add variable' })); await waitFor(() => expect(api.patch).toHaveBeenCalled());
    v.unmount(); no(); await wait(); shown('deploys'); expect(await screen.findByText(/LOG is not added yet/)).toBeInTheDocument();
  });
});
