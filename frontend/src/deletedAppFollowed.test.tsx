import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { act, render, renderHook, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { Link, MemoryRouter, Route, Routes } from 'react-router-dom';
import { api } from './api/client';
import { database, plane, resetPlane } from './components/services/v2/dbTabTestKit';
import { useDeleteSite } from './api/sites';
import { containersKey, takeOutOfProject } from './api/projectContainers';
import { ProjectServicesPage } from './pages/ProjectServicesPage';
import { ProjectContainerPage } from './pages/ProjectContainerPage';
import { useProjectServices as useHomeServices } from './pages/home/useHomeData';
import { useVariableDrafts } from './components/services/v2/app/variableDrafts';

vi.mock('./api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), patch: vi.fn(), delete: vi.fn(), put: vi.fn() } }));

const LIST = '/projects/p1/apps/';
const row = (id: string, extra = {}) => ({ id, projectId: 'p1', name: id, image: 'x:1', env: [], port: 80, replicas: 1, tier: 'FREE', status: 'ACTIVE', version: 1, ...extra });
const svc = (kind: string, id: string) => ({ kind, id, name: id, status: 'ACTIVE' });
// What the server holds: changed in both lists and on the app's own address.
const server = (...apps: ReturnType<typeof row>[]) => {
  for (const key of Object.keys(plane.routes)) if (/apps\/\w+$/.test(key)) delete plane.routes[key];
  plane.routes[LIST] = apps;
  for (const a of apps) { plane.routes[`/projects/p1/apps/${a.id}`] = a; plane.routes[`/projects/p1/apps/${a.id}/deploys*`] = []; }
  plane.routes['/projects'] = [{ id: 'prj-1', orgId: 'org-1', name: 'shop', status: 'ACTIVE', createdAt: '2026-09-27T01:00:00Z', services: [svc('database', 'p1'), ...apps.map((a) => svc('app', a.id))] }];
};
const atHome = [database()];
function Home() { return <p data-testid="home">{useHomeServices(atHome).byProject.get('p1')?.apps?.map((a) => `${a.id} ${a.status}`).join()}</p>; }
let client: QueryClient;
const show = (at: string) => render(
  <QueryClientProvider client={(client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 60_000 } } }))}>
    <MemoryRouter initialEntries={[at]}>
      <Link to="/projects/prj-1">own page</Link><Link to="/project/p1">services</Link><Link to="/">home</Link>
      <Routes>
        <Route path="/" element={<Home />} />
        <Route path="/project/:projectId" element={<ProjectServicesPage />} />
        <Route path="/projects/:projectId" element={<ProjectContainerPage />} />
      </Routes>
    </MemoryRouter>
  </QueryClientProvider>,
);
const pass = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
const user = userEvent.setup({ advanceTimers: (ms) => vi.advanceTimersByTimeAsync(ms) as unknown as void });
const cards = () => screen.queryByRole('list', { name: 'Services' })?.textContent ?? '';
const reads = (url: string) => vi.mocked(api.get).mock.calls.filter(([u]) => u === url).length;
const remove = async () => {
  await user.type(await screen.findByLabelText('Type web to confirm'), 'web');
  await user.click(screen.getByRole('button', { name: 'Delete app' }));
  await pass(50);
};
const leave = async () => { await user.click(screen.getByRole('button', { name: /close/i })); await pass(50); };
const seeOwnPageFirst = async () => {
  show('/projects/prj-1');
  await waitFor(() => expect(screen.getByTestId('project-container-page')).toHaveTextContent('web'));
  await user.click(screen.getByText('services'));
  await user.click(await screen.findByRole('link', { name: /web/ }));
  await user.click(await screen.findByRole('tab', { name: 'Settings' }));
};
const openSettings = async () => { show('/project/p1?service=app:web&tab=settings'); await pass(200); };

beforeEach(() => {
  vi.useFakeTimers({ shouldAdvanceTime: true });
  resetPlane(); useVariableDrafts.setState({ typed: {} });
  plane.config = { appHosting: true };
  plane.routes['/provision/p1'] = database({ projectName: 'Shop' } as never); plane.routes['/provision'] = [plane.routes['/provision/p1']];
  server(row('web'), row('api'));
  vi.mocked(api.delete).mockResolvedValue({ data: { id: 'web', status: 'ACTIVE', acceptedAt: '2027-01-02T10:00:00Z' } } as never);
});
afterEach(() => { vi.useRealTimers(); });

describe('a deleted app', () => {
  test('its card goes, the others stay', async () => {
    await openSettings(); await remove();
    server(row('web', { status: 'DELETING' }), row('api')); await pass(2500);
    server(row('api')); await pass(2500);
    await waitFor(() => expect(cards()).not.toContain('web')); expect(cards()).toContain('api');
  });
  test('the panel is closed: the card says Deleting and then goes', async () => {
    await openSettings(); await remove(); server(row('web', { status: 'DELETING' }), row('api')); await leave();
    expect(cards()).toContain('Deleting'); await pass(5500); expect(cards()).toContain('Deleting');
    server(row('api')); await pass(5500); expect(cards()).not.toContain('web');
    const before = reads(LIST); await pass(30_000); expect(reads(LIST)).toBe(before);
  });
  test('the deletion waits behind a deploy, the server still says ACTIVE', async () => {
    await openSettings(); await remove(); await leave();
    await pass(11_000); expect(cards()).toContain('Deleting');
    server(row('web', { status: 'DELETING' }), row('api')); await pass(5500);
    server(row('api')); await pass(5500); expect(cards()).not.toContain('web');
  });
  test('the panel is closed, and the project page read before is opened', async () => {
    await seeOwnPageFirst(); await remove(); server(row('web', { status: 'DELETING' }), row('api')); await leave(); await pass(5500);
    server(row('api')); await pass(5500); expect(cards()).not.toContain('web');
    await user.click(screen.getByText('own page')); await pass(20);
    expect(screen.getByTestId('project-container-page')).not.toHaveTextContent('web');
  });
  test('deleted again after a failed deletion, whose failure the server still shows', async () => {
    const old = { lifecycleFailure: { operation: 'deletion', reason: 'try again', at: '2027-01-02T09:00:00Z' }, status: 'DELETING' };
    server(row('web', old), row('api')); await openSettings(); await remove(); await leave();
    await pass(5500); server(row('api')); await pass(11_000); expect(cards()).not.toContain('web');
  });
  test('accepted, then refused for a deploy that runs: the typed variable is still there', async () => {
    useVariableDrafts.getState().keep('p1/web', { name: 'KEY', value: 'typed' } as never);
    await openSettings(); await remove(); await pass(2500);
    server(row('web', { lifecycleFailure: { operation: 'deletion', reason: 'a deploy is running', at: '2027-01-02T10:03:00Z' } }), row('api')); await pass(3000);
    expect(screen.getByRole('alert')).toHaveTextContent('a deploy is running');
    expect(useVariableDrafts.getState().typed['p1/web']).toBeDefined(); await waitFor(() => expect(cards()).not.toContain('Deleting')); expect(cards()).toContain('web');
  });
  test('closed early, then gone: what was typed for it is dropped', async () => {
    useVariableDrafts.getState().keep('p1/web', { name: 'KEY', value: 'typed' } as never);
    await openSettings(); await remove(); await leave(); server(row('api')); await pass(5500);
    expect(useVariableDrafts.getState().typed['p1/web']).toBeUndefined();
  });
  test('home reads the same list after half a minute: it does not say Running again', async () => {
    await openSettings(); await remove(); await leave(); await user.click(screen.getByText('own page')); await pass(31_000);
    await user.click(screen.getByText('home')); await pass(200);
    expect(screen.getByTestId('home')).toHaveTextContent('web DELETING,api ACTIVE');
  });
  test('the server lost the deletion (it restarted while it waited): the card says what the server says, and the reading ends', async () => {
    await openSettings(); await remove(); await leave(); await pass(120_000); expect(cards()).toContain('Deleting');
    await pass(200_000); expect(cards()).toContain('web'); expect(cards()).not.toContain('Deleting');
    const before = reads(LIST); await pass(60_000); expect(reads(LIST)).toBe(before);
  });
  test('two apps deleted one after the other: each goes by itself', async () => {
    vi.mocked(api.delete).mockImplementation(((u: string) => Promise.resolve({ data: { id: u.split('/').pop(), status: 'ACTIVE', acceptedAt: '2027-01-02T10:00:00Z' } })) as never);
    await openSettings(); await remove(); await leave();
    await user.click(screen.getByRole('link', { name: /api/ })); await user.click(await screen.findByRole('tab', { name: 'Settings' }));
    await user.type(await screen.findByLabelText('Type api to confirm'), 'api'); await user.click(screen.getByRole('button', { name: 'Delete app' })); await pass(50); await leave();
    server(row('api', { status: 'DELETING' })); await pass(5500); expect(cards()).not.toContain('web'); expect(cards()).toContain('Deleting');
    server(); await pass(5500); expect(cards()).not.toContain('api');
  });
  test('the list cannot be read for a while: the card stays Deleting, and it goes when the server answers again', async () => {
    await openSettings(); await remove(); await leave(); plane.failing.add(LIST); await pass(11_000);
    expect(cards()).toContain('Deleting'); plane.failing.delete(LIST); server(row('api')); await pass(5500); expect(cards()).not.toContain('web');
  });
  test('the panel stays open to the end: the project page read before has it no more, and nothing says it is missing', async () => {
    await seeOwnPageFirst(); await remove(); server(row('web', { status: 'DELETING' }), row('api')); await pass(2500);
    const before = reads(LIST); await pass(11_000); expect(reads(LIST)).toBe(before);
    server(row('api')); await pass(2500); await waitFor(() => expect(cards()).not.toContain('web')); expect(screen.queryByText(/not in this project/)).toBeNull();
    await user.click(screen.getByText('own page')); await pass(20);
    expect(screen.getByTestId('project-container-page')).not.toHaveTextContent('web');
  });
  test('honest: refused at once, the card stays', async () => {
    vi.mocked(api.delete).mockRejectedValue({ response: { status: 409, data: { error: 'remove it first' } } });
    await openSettings(); await remove(); await pass(11_000);
    expect(screen.getByRole('alert')).toHaveTextContent('remove it first'); expect(cards()).toContain('web'); expect(cards()).not.toContain('Deleting');
  });
  test('closed early and it fails: the card stays and the reading ends', async () => {
    await openSettings(); await remove(); await leave();
    server(row('web', { lifecycleFailure: { operation: 'deletion', reason: 'no', at: '2027-01-02T10:03:00Z' } }), row('api')); await pass(5500);
    expect(cards()).toContain('web'); expect(cards()).not.toContain('Deleting');
    const before = reads(LIST); await pass(30_000); expect(reads(LIST)).toBe(before);
  });
  test('a 404 from elsewhere: the next read puts the card back', async () => {
    await openSettings(); await remove(); delete plane.routes['/projects/p1/apps/web']; await pass(3000);
    await waitFor(() => expect(cards()).toContain('web')); expect(cards()).toContain('api');
  });
  test('an answer from before the deletion arrives last, and another app added meanwhile is there', async () => {
    await openSettings(); await remove(); server(row('web', { status: 'DELETING' }), row('api'));
    const base = vi.mocked(api.get).getMockImplementation()!; let late = () => {}; let held = false;
    vi.mocked(api.get).mockImplementation(((u: string, c: never) => {
      if (u !== LIST || held) return base(u, c);
      held = true; return new Promise((r) => { late = () => r({ data: [row('web'), row('api')] }); });
    }) as never);
    void client.invalidateQueries({ queryKey: ['apps', 'p1'], exact: true }); await pass(20); expect(held).toBe(true);
    server(row('api'), row('extra')); await pass(3000); late(); await pass(200);
    expect(cards()).not.toContain('web'); expect(cards()).toContain('extra');
  });
});

test('a deleted site leaves its own list and the project page, before either is read again', async () => {
  const qc = new QueryClient();
  qc.setQueryData(['sites', 'p1'], [{ id: 's1' }, { id: 's2' }]);
  qc.setQueryData(containersKey, [{ id: 'prj-1', services: [svc('site', 's1'), svc('site', 's2'), svc('app', 's1')] }]);
  const { result } = renderHook(() => useDeleteSite('p1', 's1'), { wrapper: ({ children }) => <QueryClientProvider client={qc}>{children}</QueryClientProvider> });
  await act(() => result.current.mutateAsync());
  expect(qc.getQueryData(['sites', 'p1'])).toEqual([{ id: 's2' }]);
  expect(qc.getQueryData(containersKey)).toEqual([{ id: 'prj-1', services: [svc('site', 's2'), svc('app', 's1')] }]);
});

test('a read nobody watches any more, begun before the deletion, does not bring it back', async () => {
  const qc = new QueryClient(); let late: (held: unknown) => void = () => undefined;
  const old = [{ id: 'prj-1', services: [svc('app', 'web')] }];
  qc.setQueryData(containersKey, old);
  const reading = qc.fetchQuery({ queryKey: containersKey, queryFn: () => new Promise((r) => { late = r; }) }).catch(() => undefined);
  await takeOutOfProject(qc, 'app', 'web'); late(old); await reading;
  expect(qc.getQueryData(containersKey)).toEqual([{ id: 'prj-1', services: [] }]);
});
