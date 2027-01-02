import { useEffect } from 'react';
import { beforeEach, describe, expect, test, vi } from 'vitest';
import { act, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes, useNavigate } from 'react-router-dom';
import { api } from './api/client';
import type { App } from './api/apps';
import { LifecycleActions } from './components/containers/LifecycleActions';
import { SettingsV2 } from './components/project/v2/settings/SettingsV2';
import { database, plane, resetPlane } from './components/services/v2/dbTabTestKit';
import { useVariableDrafts } from './components/services/v2/app/variableDrafts';
import { ContainersPage } from './pages/ContainersPage';
import { ProjectContainerPage } from './pages/ProjectContainerPage';
import { ProjectServicesPage } from './pages/ProjectServicesPage';

vi.mock('./api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), patch: vi.fn(), delete: vi.fn(), put: vi.fn() } }));

const APPS = '/projects/p1/apps/';
const APP = '/projects/p1/apps/api';
const app = (extra: object = {}) => ({
  id: 'api', projectId: 'p1', name: 'api', image: 'x:1', port: 80, replicas: 1, tier: 'FREE', status: 'ACTIVE', version: 1, ...extra,
  env: [{ name: 'DATABASE_URL', kind: 'reference', reference: { sourceKind: 'database', sourceName: 'app', variable: 'DATABASE_URL' } }],
}) as unknown as App;
const site = { id: 'web', projectId: 'p1', name: 'web', hostname: 'web.example.test', url: 'https://web.example.test', spaFallback: true, kind: 'static', createdAt: '2026-10-01T00:00:00Z', updatedAt: '2026-10-01T00:00:00Z' };
const ACCEPTED = '2026-10-01T00:00:00Z';

let client: QueryClient;
const moves: { to?: (path: string) => void } = {};
const go = (path: string) => moves.to!(path);
function Routed() { const to = useNavigate(); useEffect(() => { moves.to = to; }, [to]); return null; }
// The page with the cache rules of the real one: an answer counts as fresh for a minute.
const open = (search: string) => {
  client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 60_000, refetchOnWindowFocus: false } } });
  render(
    <QueryClientProvider client={client}><MemoryRouter initialEntries={[`/project/p1${search}`]}><Routed />
      <Routes>
        <Route path="/project/:projectId" element={<ProjectServicesPage />} />
        <Route path="/project/:projectId/containers" element={<ContainersPage />} />
        <Route path="/old/:projectId" element={<LifecycleActions app={app()} deployed onError={vi.fn()} followMs={10} />} />
        <Route path="/projects/:projectId" element={<ProjectContainerPage />} />
        <Route path="/settings/:projectId" element={<SettingsV2 />} />
        <Route path="*" element={<p>elsewhere</p>} />
      </Routes>
    </MemoryRouter></QueryClientProvider>,
  );
};
const card = (name: RegExp) => within(screen.getByRole('list', { name: 'Services' })).queryByRole('link', { name });
const pause = (ms: number) => act(async () => { await new Promise((r) => setTimeout(r, ms)); });
const press = async (name: string | RegExp) => userEvent.click(await screen.findByRole('button', { name }));
const status = (now: string) => { plane.routes[APP] = app({ status: now }); plane.routes[APPS] = [plane.routes[APP]]; };
const gone = () => { delete plane.routes[APP]; plane.routes[APPS] = []; };
const deleteApp = async () => {
  await userEvent.type(await screen.findByLabelText('Type api to confirm'), 'api');
  await press('Delete app');
};
// Every later read of the address waits until its answer is given by hand.
const hold = (address: string) => {
  const answers: ((data: unknown) => void)[] = [];
  const before = vi.mocked(api.get).getMockImplementation()!;
  vi.mocked(api.get).mockImplementation(((url: string) => (url === address ? new Promise((yes) => { answers.push((data) => yes({ data })); }) : before(url))) as never);
  return answers;
};

beforeEach(() => {
  resetPlane(); useVariableDrafts.setState({ typed: {} });
  localStorage.setItem('auth_user', JSON.stringify({ id: '1' }));
  plane.config = { appHosting: true, sites: true };
  Object.assign(plane.routes, {
    '/provision/p1': database({ projectName: 'Shop', databaseName: 'app' }), '/provision': [database({ databaseName: 'app' })], '/projects': [], '/tiers': [],
    [`${APP}/deploys*`]: [], '/projects/p1/sites/': [site], '/projects/p1/sites/web': site, '/projects/p1/sites/web/*': [],
    '/projects/p1/storage/buckets': [{ id: 'b1', projectId: 'p1', name: 'avatars', public: false }],
    '/projects/p1/functions/runtime/status': { status: 'healthy', healthy: true },
    '/projects/p1/functions': [{ id: 'hello', projectId: 'p1', name: 'hello', files: [], active: true, version: 1, updatedAt: ACCEPTED }],
  });
  status('ACTIVE');
  vi.mocked(api.delete).mockImplementation((async () => { gone(); return { data: { id: 'api', status: 'DELETING', acceptedAt: ACCEPTED } }; }) as never);
});

describe('a deleted app leaves the page without a reload', () => {
  test('its card and its line to the database go, and the others stay', async () => {
    open('?service=app:api&tab=settings'); await deleteApp();
    await screen.findByRole('region', { name: 'Services canvas' });
    await waitFor(() => expect(card(/^api/)).toBeNull());
    expect(screen.queryByText('DATABASE_URL')).toBeNull(); expect(card(/^web/)).not.toBeNull();
    expect(screen.queryByText(/That service is not in this project/)).toBeNull();
  });
  test('the list answers late: the card is gone already', async () => {
    open('?service=app:api&tab=settings'); await screen.findByLabelText('Type api to confirm');
    hold(APPS); await deleteApp(); await screen.findByRole('region', { name: 'Services canvas' });
    await waitFor(() => expect(card(/^api/)).toBeNull());
  });
  test('an older answer that was on its way does not bring the card back', async () => {
    open('?service=app:api&tab=settings'); await screen.findByLabelText('Type api to confirm');
    const answers = hold(APPS); act(() => { void client.refetchQueries({ queryKey: ['apps', 'p1'], exact: true }); });
    await deleteApp(); await screen.findByRole('region', { name: 'Services canvas' });
    await act(async () => { answers[0]([app()]); }); await pause(100);
    expect(card(/^api/)).toBeNull();
  });
  test('the list cannot be read afterwards: the card is gone, and nothing says that the delete failed', async () => {
    open('?service=app:api&tab=settings'); await screen.findByLabelText('Type api to confirm');
    plane.failing.add(APPS); await deleteApp(); await screen.findByRole('region', { name: 'Services canvas' }); await pause(100);
    expect(card(/^api/)).toBeNull(); expect(screen.queryByText(/not deleted/)).toBeNull();
  });
  test('the older list of apps has it no more either', async () => {
    open('?service=app:api&tab=settings'); await deleteApp(); await screen.findByRole('region', { name: 'Services canvas' });
    hold(APPS); act(() => go('/project/p1/containers')); await pause(100);
    expect(screen.queryByText('api')).toBeNull();
  });
  test('deleted from the older page: the list it returns to has it no more', async () => {
    open(''); await screen.findByRole('region', { name: 'Services canvas' }); await waitFor(() => expect(card(/^api/)).not.toBeNull());
    act(() => go('/old/p1')); await press('Delete'); await press(/Delete/); await pause(150);
    expect(screen.queryByText('api')).toBeNull(); expect(client.getQueryData(['apps', 'p1'])).toEqual([]);
  });
  test('the panel is closed while the app is being deleted: the card says Deleting and then goes', async () => {
    vi.mocked(api.delete).mockImplementation((async () => { status('DELETING'); return { data: { id: 'api', status: 'DELETING', acceptedAt: ACCEPTED } }; }) as never);
    plane.routes['/projects'] = [{ id: 'prj-1', orgId: 'org-1', name: 'Shop', status: 'ACTIVE', createdAt: ACCEPTED, services: [{ kind: 'app', id: 'api', name: 'api', status: 'ACTIVE' }] }];
    useVariableDrafts.getState().keep('p1/api/MODE', { name: 'MODE', value: 'b', secret: false });
    open('?service=app:api&tab=settings'); await deleteApp(); await screen.findByText(/Deleting… this can take/);
    act(() => go('/project/p1')); await screen.findByRole('region', { name: 'Services canvas' });
    await waitFor(() => expect(card(/^api.*Deleting/)).not.toBeNull());
    gone(); plane.routes['/projects'] = []; await waitFor(() => expect(card(/^api/)).toBeNull(), { timeout: 8000 });
    await waitFor(() => expect(client.getQueryData(['instances', 'containers'])).toEqual([]));
    expect(window.dispatchEvent(new Event('beforeunload', { cancelable: true }))).toBe(true);
  }, 15_000);
  test('honest: a delete that is refused or cannot be finished keeps the card and says why', async () => {
    vi.mocked(api.delete).mockRejectedValueOnce({ response: { status: 409, data: { error: 'a deploy is rolling out' } } });
    open('?service=app:api&tab=settings'); await deleteApp(); expect(await screen.findByText(/a deploy is rolling out/)).toBeInTheDocument(); expect(card(/^api/)).not.toBeNull();
    vi.mocked(api.delete).mockImplementationOnce((async () => { plane.routes[APP] = app({ status: 'DELETING', lifecycleFailure: { operation: 'deletion', reason: 'the disk is still in use', at: ACCEPTED } }); plane.routes[APPS] = [plane.routes[APP]]; return { data: { acceptedAt: ACCEPTED } }; }) as never);
    await press('Delete app'); expect(await screen.findByText(/the disk is still in use/)).toBeInTheDocument(); expect(card(/^api/)).not.toBeNull();
  });
});

describe('the other services, deleted while the page is open', () => {
  beforeEach(() => { plane.failing = new Set(); });
  const kinds = [
    { kind: 'site', search: '?service=site:web&tab=settings', list: '/projects/p1/sites/', one: '/projects/p1/sites/web', button: 'Delete', typed: 'web', confirm: 'Delete site', left: /^web/ },
    { kind: 'bucket', search: '?service=storage:avatars&tab=settings', list: '/projects/p1/storage/buckets', one: '', button: 'Delete bucket', typed: 'avatars', confirm: 'Delete bucket', left: /^avatars/ },
  ];
  for (const { kind, search, list, one, button, typed, confirm, left } of kinds) {
    const remove = async () => {
      vi.mocked(api.delete).mockImplementation((async () => { plane.routes[list] = []; delete plane.routes[one]; return { data: {} }; }) as never);
      open(search); await press(button);
      const dialog = await screen.findByRole('dialog'); await userEvent.type(within(dialog).getByRole('textbox'), typed);
      await userEvent.click(within(dialog).getByRole('button', { name: confirm }));
    };
    test(`a ${kind}: its card goes`, async () => {
      await remove(); await screen.findByRole('region', { name: 'Services canvas' }); await waitFor(() => expect(card(left)).toBeNull());
    });
  }
  test('a function: it goes from its table', async () => {
    vi.mocked(api.delete).mockImplementation((async () => { plane.routes['/projects/p1/functions'] = []; return { data: {} }; }) as never);
    open('?service=functions'); await press(/Delete/);
    const dialog = await screen.findByRole('dialog'); await userEvent.type(within(dialog).getByRole('textbox'), 'hello');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Delete' }));
    expect(await screen.findByText('No functions in this project.')).toBeInTheDocument();
  });
});

describe('the page of the project, opened after the deletion', () => {
  const held = (services: object[]) => [{ id: 'prj-1', orgId: 'org-1', name: 'Shop', status: 'ACTIVE', namespace: 'ns', createdAt: ACCEPTED, services }];
  const first = { kind: 'database', id: 'p1', name: 'main', status: 'ACTIVE' };
  const ledger = { kind: 'database', id: 'p2', name: 'ledger', status: 'PENDING_DELETION' };
  const rows = async () => (await screen.findAllByTestId('service-row')).map((row) => row.textContent);

  test('a deleted app is not listed there, also before the project is read again', async () => {
    plane.routes['/projects'] = held([first, { kind: 'app', id: 'api', name: 'api', status: 'ACTIVE' }]);
    open('?service=app:api&tab=settings'); await screen.findByLabelText('Type api to confirm');
    act(() => go('/projects/prj-1')); expect(await rows()).toHaveLength(2);
    act(() => go('/project/p1?service=app:api&tab=settings')); hold('/projects'); await deleteApp(); await screen.findByRole('region', { name: 'Services canvas' }); await pause(50);
    act(() => go('/projects/prj-1')); expect(await rows()).toHaveLength(1);
  });
  test('a deleted site is not listed there', async () => {
    plane.routes['/projects'] = held([first, { kind: 'site', id: 'web', name: 'web', status: 'ACTIVE' }]);
    vi.mocked(api.delete).mockImplementation((async () => { plane.routes['/projects/p1/sites/'] = []; plane.routes['/projects'] = held([first]); delete plane.routes['/projects/p1/sites/web']; return { data: {} }; }) as never);
    open(''); act(() => go('/projects/prj-1')); expect(await rows()).toHaveLength(2);
    act(() => go('/project/p1?service=site:web&tab=settings')); await press('Delete');
    const dialog = await screen.findByRole('dialog'); await userEvent.type(within(dialog).getByRole('textbox'), 'web'); await userEvent.click(within(dialog).getByRole('button', { name: 'Delete site' }));
    await screen.findByRole('region', { name: 'Services canvas' }); await pause(50);
    act(() => go('/projects/prj-1')); expect(await rows()).toHaveLength(1);
  });
  test('a second database that is deleted now is not listed there', async () => {
    plane.routes['/projects'] = held([first, ledger]); plane.routes['/provision'] = [database({ databaseName: 'app' }), database({ projectId: 'p2', databaseName: 'ledger_db', status: 'PENDING_DELETION' })];
    plane.routes['/provision/p2'] = database({ projectId: 'p2', databaseName: 'ledger_db', status: 'PENDING_DELETION', deletionDueAt: '2026-12-25T00:00:00Z' });
    plane.routes['/projects/p2/apps/'] = []; plane.routes['/orgs/org-1/my-access'] = { actions: { 'project:Delete': true } };
    open(''); act(() => go('/projects/prj-1')); expect(await rows()).toHaveLength(2);
    vi.mocked(api.delete).mockImplementation((async () => { plane.routes['/projects'] = held([first]); delete plane.routes['/provision/p2']; return { data: { status: 'DEPROVISIONED' } }; }) as never);
    act(() => go('/settings/p2')); await userEvent.click(await screen.findByTestId('delete-now-btn'));
    await userEvent.type(await screen.findByTestId('confirm-input'), 'p2'); await userEvent.click(screen.getByTestId('modal-confirm'));
    await screen.findByText('elsewhere'); act(() => go('/projects/prj-1')); await waitFor(async () => expect(await rows()).toHaveLength(1));
  });
});
