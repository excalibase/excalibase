import { beforeEach, describe, expect, test, vi } from 'vitest';
import { cleanup, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { api } from './api/client';
import { database, plane, renderTab, resetPlane } from './components/services/v2/dbTabTestKit';
import { LifecycleCard } from './components/project/v2/settings/LifecycleCard';
import { DeleteDatabaseModal } from './components/containers/DeleteDatabaseModal';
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
  cleanup(); resetPlane(); plane.config = { appHosting: true }; two();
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
const one = () => { plane.routes['/projects'] = [{ id: 'prj-1', orgId: 'org-1', name: 's', status: 'ACTIVE', namespace: 'ns', createdAt: '2026-09-27T01:00:00Z', services: [svc('p1', 'main')] }]; plane.routes['/provision'] = [main]; };
describe('an app on the second database', () => {
  test('01 second database paused, its app added from its own page', async () => { const d = await ask(second); await settled(d); expect(names(d, FAIL)).toEqual(['umami']); expect(names(d, KEEP)).toEqual(['web']); });
  test('02 first database paused, the app of the second stays', async () => { const d = await ask(main); await settled(d); expect(names(d, FAIL)).toEqual(['web']); expect(names(d, KEEP)).toEqual(['umami']); });
  test('03 an app that uses both is named for each', async () => { plane.routes[A2] = [app('both', 'p2', [ref('stats'), ref('app', 'SHOP')])]; const d = await ask(main); await settled(d); expect(names(d, FAIL)).toEqual(['web', 'both']); });
  test('04 two databases of one inner name, references by id', async () => { const b = database({ projectId: 'p2', databaseName: 'app' }); two(main, b); plane.routes[A2] = [app('umami', 'p2', [ref('p2')])]; const d = await ask(b); await settled(d); expect(names(d, FAIL)).toEqual(['umami']); expect(names(d, KEEP)).toEqual(['web']); });
  test('05 an old reference by a shared name is never called safe', async () => { const b = database({ projectId: 'p2', databaseName: 'app' }); two(main, b); plane.routes[A2] = [app('umami', 'p2', [ref('app')])]; const d = await ask(b); await settled(d); expect(names(d, FAIL)).toEqual(['umami']); });
  test('06 the second list cannot be read: says so, pause still works', async () => { plane.failing.add(A2); const d = await ask(second); expect(await within(d).findByText(/could not be read just now/)).toBeInTheDocument(); await userEvent.click(within(d).getByRole('button', { name: 'Yes, pause' })); expect(api.post).toHaveBeenCalled(); });
  test('07 the second list hangs: looks up, pause still works', async () => { const was = vi.mocked(api.get).getMockImplementation()!; vi.mocked(api.get).mockImplementation(((u: string) => (u === A2 ? new Promise(() => undefined) : was(u))) as never); const d = await ask(second); await new Promise((r) => setTimeout(r, 200)); expect(within(d).getByText('Looking up the running apps…')).toBeInTheDocument(); await userEvent.click(within(d).getByRole('button', { name: 'Yes, pause' })); expect(api.post).toHaveBeenCalled(); });
  test('08 first database leaving: its list is not asked, the app of the second is named', async () => { two(main, second, 'PENDING_DELETION'); plane.failing.add(A1); const d = await ask(second); await settled(d); expect(names(d, FAIL)).toEqual(['umami']); });
  test('09 delete dialog of the second names its app', async () => { renderTab(<DeleteDatabaseModal open project={second} legacyMessage="x" onClose={vi.fn()} onConfirm={vi.fn()} loading={false} />); expect(await screen.findByText(/These apps read it and lose it: umami\./)).toBeInTheDocument(); });
  test('09b one database: its delete dialog opens and asks one list', async () => { one(); renderTab(<DeleteDatabaseModal open project={main} legacyMessage="only one" onClose={vi.fn()} onConfirm={vi.fn()} loading={false} />); await waitFor(() => expect(screen.getByRole('dialog')).toHaveTextContent('only one')); expect(screen.getByRole('dialog')).not.toHaveTextContent('could not be listed'); expect(vi.mocked(api.get).mock.calls.filter(([u]) => String(u).endsWith('/apps/')).map(([u]) => u)).toEqual([A1]); });
  test('10 HONEST one database: same lists, one list of apps asked', async () => { plane.routes['/projects'] = [{ id: 'prj-1', orgId: 'org-1', name: 's', status: 'ACTIVE', namespace: 'ns', createdAt: '2026-09-27T01:00:00Z', services: [svc('p1', 'main')] }]; const d = await ask(main); await settled(d); expect(names(d, FAIL)).toEqual(['web']); expect(d).not.toHaveTextContent('Only the database'); expect(d).not.toHaveTextContent('until its next deploy'); expect(vi.mocked(api.get).mock.calls.filter(([u]) => String(u).endsWith('/apps/')).map(([u]) => u)).toEqual([A1]); });
  test('23 a changed variable that is not deployed yet: the dialog does not promise too much', async () => { const d = await ask(second); await settled(d); expect(d).toHaveTextContent('still uses the old ones until its next deploy'); });
});
