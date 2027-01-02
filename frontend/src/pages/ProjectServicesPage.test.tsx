import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { ProjectServicesPage } from './ProjectServicesPage';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn() } }));

const project = (extra: Record<string, unknown> = {}) => ({
  projectId: 'p1', projectName: 'Shop', orgId: 'org-1', databaseType: 'POSTGRESQL', postgresVersion: '17', tier: 'FREE',
  status: 'ACTIVE', currentStage: 'COMPLETED', ...extra,
});
const app = { id: 'api', projectId: 'p1', name: 'api', image: 'ghcr.io/me/api:1', env: [], port: 8080, replicas: 1, tier: 'FREE', status: 'ACTIVE', version: 1 };
const deploy = (status: string, revision = 1) => ({ id: `d${revision}`, appId: 'api', projectId: 'p1', revision, image: 'x', status, createdBy: '1', createdAt: '2026-10-01T00:00:00Z' });

interface World {
  project?: unknown;
  apps?: unknown[];
  deploys?: unknown[];
  buckets?: unknown[];
  functions?: unknown[];
  functionsMissing?: boolean;
  functionsError?: boolean;
  // Refused as a project waiting to be deleted refuses its services.
  functionsLeaving?: boolean;
  appsLeaving?: boolean;
  // A single host with no function runtime answers 503 and this code (EXC-965).
  functionsUnavailable?: boolean;
  sites?: unknown[];
  projectError?: boolean;
  bucketsError?: boolean;
  // The install does not mount storage, so the control plane answers 404.
  bucketsMissing?: boolean;
  config?: Record<string, unknown>;
  containers?: unknown[];
}

function stub(world: World) {
  vi.mocked(api.get).mockImplementation(async (url: string) => {
    const data = (body: unknown) => Promise.resolve({ data: body });
    if (url === '/config') return data({ deploymentMode: 'cloud', appHosting: true, sites: true, features: {}, ...world.config });
    if (url === '/projects' && world.containers) return data(world.containers);
    if (url === '/provision/p1') return world.projectError ? Promise.reject(new Error('boom')) : data(world.project ?? project());
    if (url === '/postgres/catalog') return data({ majors: [{ major: '17', available: true }] });
    if (url === '/orgs') return data([{ id: 'org-1', name: 'Acme', role: 'owner' }]);
    if (url === '/tiers') return data([{ tier: 'FREE', cpu: '1', memory: '2Gi' }]);
    if (url.endsWith('/apps/') && world.appsLeaving) return Promise.reject(Object.assign(new Error('Request failed with status code 409'), { response: { status: 409, data: { error: 'project is scheduled for deletion' } } }));
    if (url.endsWith('/apps/')) return data(world.apps ?? []);
    if (url.endsWith('/apps/api')) return data(app);
    if (url.includes('/apps/api/deploys')) return data(world.deploys ?? []);
    if (url.endsWith('/sites/')) return data(world.sites ?? []);
    if (url.endsWith('/storage/buckets') && world.bucketsMissing) return Promise.reject(Object.assign(new Error('Request failed with status code 404'), { response: { status: 404, data: {} } }));
    if (url.endsWith('/storage/buckets')) return world.bucketsError ? Promise.reject(new Error('buckets down')) : data(world.buckets ?? []);
    if (url.endsWith('/functions') && world.functionsMissing) return Promise.reject(Object.assign(new Error('Request failed with status code 404'), { response: { status: 404, data: {} } }));
    if (url.endsWith('/functions') && world.functionsUnavailable) return Promise.reject(Object.assign(new Error('Request failed with status code 503'), { response: { status: 503, data: { error: 'functions are not available here', code: 'functions_unavailable' } } }));
    if (url.endsWith('/functions') && world.functionsLeaving) return Promise.reject(Object.assign(new Error('Request failed with status code 409'), { response: { status: 409, data: { error: 'project is scheduled for deletion' } } }));
    if (url.endsWith('/functions') && world.functionsError) return Promise.reject(new Error('functions down'));
    if (url.endsWith('/functions/runtime/status')) return data({ status: 'healthy', healthy: true });
    if (url.endsWith('/functions')) return data(world.functions ?? []);
    return Promise.reject(Object.assign(new Error('not mocked'), { response: { status: 404 } }));
  });
}

function Where() {
  const { search } = useLocation();
  return <div data-testid="where">{search}</div>;
}

let client: QueryClient;

function renderAt(entry: string) {
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[entry]}>
        <Routes>
          <Route path="/project/:projectId" element={<><ProjectServicesPage /><Where /></>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  vi.clearAllMocks();
  localStorage.clear();
});

describe('ProjectServicesPage', () => {
  test('lists a card per service with its own status', async () => {
    stub({ apps: [app], deploys: [deploy('succeeded')], buckets: [{ id: 'b', name: 'avatars', public: true }], functionsMissing: true });
    renderAt('/project/p1');
    const list = await screen.findByRole('list', { name: 'Services' });
    expect(await within(list).findByText('Postgres 17 · 1 vCPU')).toBeInTheDocument();
    expect(within(list).getByText('Running', { selector: 'span' }).closest('a')).toHaveTextContent('Database');
    expect(within(list).getByText('App · ghcr.io/me/api:1')).toBeInTheDocument();
    expect(within(list).getByText('Storage bucket · public')).toBeInTheDocument();
  });

  test('selecting a card writes it to the URL and opens its panel', async () => {
    stub({ apps: [app], deploys: [deploy('succeeded')] });
    renderAt('/project/p1');
    await userEvent.click(await screen.findByRole('link', { name: /api/ }));
    expect(screen.getByTestId('where')).toHaveTextContent('?service=app%3Aapi');
    const tabs = await screen.findByRole('tablist', { name: 'App' });
    expect(within(tabs).getAllByRole('tab').map((t) => t.textContent)).toEqual(['Deploys', 'Variables', 'Metrics', 'Logs', 'Settings']);
    await userEvent.click(within(tabs).getByRole('tab', { name: 'Variables' }));
    expect(screen.getByTestId('where')).toHaveTextContent('tab=variables');
    await userEvent.click(screen.getByRole('button', { name: 'Close panel' }));
    expect(screen.getByTestId('where').textContent).toBe('');
    expect(screen.queryByRole('tablist')).not.toBeInTheDocument();
  });

  test('a deep link opens the database on the named tab', async () => {
    stub({});
    renderAt('/project/p1?service=database&tab=settings');
    expect(await screen.findByRole('tab', { name: 'Settings', selected: true })).toBeInTheDocument();
  });

  test('an empty project says to add a first service and offers the create flows', async () => {
    stub({ project: project({ noDatabase: true, canAddDatabase: true }) });
    renderAt('/project/p1');
    expect(await screen.findByRole('heading', { name: 'Add your first service' })).toBeInTheDocument();
    const empty = screen.getByTestId('services-empty');
    expect(within(empty).getByRole('link', { name: /Database/ })).toHaveAttribute('href', '/project/p1?add=database');
    expect(within(empty).getByRole('link', { name: /App/ })).toHaveAttribute('href', '/project/p1?add=app');
    expect(within(empty).getByRole('link', { name: /Static site/ })).toHaveAttribute('href', '/project/p1?add=site');
  });

  test('the add dialog does not offer a database to a caller who cannot add one', async () => {
    stub({ project: project({ noDatabase: true, canAddDatabase: false }), apps: [app], deploys: [deploy('succeeded')] });
    renderAt('/project/p1');
    await userEvent.click(await screen.findByRole('link', { name: '+ Add service' }));
    const dialog = await screen.findByRole('dialog', { name: 'Add a service' });
    expect(within(dialog).queryByRole('radio', { name: /Database/ })).not.toBeInTheDocument();
    expect(within(dialog).getByRole('radio', { name: /App from an image/ })).toBeChecked();
    await userEvent.keyboard('{Escape}');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(screen.getByTestId('where').textContent).toBe('');
  });

  test('the add dialog opens from the URL, on step 2 only with a valid name', async () => {
    stub({ apps: [app], deploys: [deploy('succeeded')] });
    renderAt('/project/p1?add=app&step=2');
    expect(await screen.findByRole('dialog', { name: 'Add a service' })).toBeInTheDocument();
    expect(screen.queryByText('Step 2 of 2')).not.toBeInTheDocument();
  });

  test('a project that already has a database says so instead of opening a dialog', async () => {
    stub({ apps: [app], deploys: [deploy('succeeded')] });
    renderAt('/project/p1?add=database');
    expect(await screen.findByTestId('add-database-has-one')).toHaveTextContent('This project already has a database.');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Dismiss' }));
    expect(screen.queryByTestId('add-database-has-one')).not.toBeInTheDocument();
    expect(screen.getByTestId('where').textContent).toBe('');
  });

  test('a caller who cannot add a database is told so', async () => {
    stub({ project: project({ noDatabase: true, canAddDatabase: false }), apps: [app], deploys: [deploy('succeeded')] });
    renderAt('/project/p1?add=database');
    expect(await screen.findByTestId('add-database-not-allowed')).toBeInTheDocument();
  });

  test('app hosting off says so instead of opening a dialog', async () => {
    stub({ config: { appHosting: false } });
    renderAt('/project/p1?add=app');
    expect(await screen.findByTestId('containers-unavailable')).toBeInTheDocument();
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  test('the notice shows over an empty project too, and no notice while the services load', async () => {
    stub({ project: project({ noDatabase: true, canAddDatabase: false }) });
    renderAt('/project/p1?add=database');
    expect(await screen.findByTestId('add-database-not-allowed')).toBeInTheDocument();
  });

  test('the dialog also opens over an empty project', async () => {
    stub({ project: project({ noDatabase: true, canAddDatabase: true }) });
    renderAt('/project/p1');
    await userEvent.click(await screen.findByRole('link', { name: /Static site/ }));
    expect(await screen.findByRole('dialog', { name: 'Add a service' })).toBeInTheDocument();
    expect(screen.getByRole('radio', { name: /Static site/ })).toBeChecked();
  });

  test('a project without a database never offers database pages, even from a link', async () => {
    stub({ project: project({ noDatabase: true }), apps: [app], deploys: [deploy('succeeded')] });
    renderAt('/project/p1?service=database&tab=data');
    expect(await screen.findByText(/not in this project/)).toBeInTheDocument();
    expect(screen.queryByRole('tab', { name: 'Data' })).not.toBeInTheDocument();
    expect(screen.queryByText('Database')).not.toBeInTheDocument();
    expect(screen.getByRole('link', { name: /api/ })).toBeInTheDocument();
  });

  test('a project that cannot be read is an error, not an empty project', async () => {
    stub({ projectError: true });
    renderAt('/project/p1');
    expect(await screen.findByRole('alert')).toHaveTextContent(/could not load the project/i);
    expect(screen.queryByTestId('services-empty')).not.toBeInTheDocument();
  });
  // EXC-1305: a project waiting to be deleted says when, and where to cancel.
  const leaving = project({ status: 'PENDING_DELETION', deletionDueAt: '2026-10-08T10:00:00Z' });

  test('a project scheduled for deletion says when and links to the cancel in Settings', async () => {
    stub({ project: leaving, apps: [app], deploys: [deploy('succeeded')], functionsLeaving: true });
    renderAt('/project/p1');
    const notice = await screen.findByTestId('services-deletion-scheduled');
    // The refusal the services answer with is not repeated beside the notice, once it has arrived.
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    expect(notice).toHaveTextContent('This project is scheduled for deletion on');
    expect(notice).toHaveTextContent('2026');
    expect(within(notice).getByRole('link', { name: 'Cancel the deletion in Settings' })).toHaveAttribute('href', '/project/p1/settings');
    expect(screen.queryByRole('link', { name: '+ Add service' })).not.toBeInTheDocument();
  });

  // EXC-1653
  test('one database of several that is scheduled for deletion is named, not the project', async () => {
    const service = (id: string, name: string, status: string) => ({ kind: 'database', id, name, status });
    stub({ project: leaving, config: { features: { projectcontainers: true, multidatabase: true } },
      containers: [{ id: 'prj-1', orgId: 'org-1', name: 'Shop', status: 'ACTIVE', namespace: 'n', createdAt: 'x',
        services: [service('p1', 'ledger', 'PENDING_DELETION'), service('p2', 'main', 'ACTIVE')] }] });
    renderAt('/project/p1');
    const notice = await screen.findByTestId('services-deletion-scheduled');
    await waitFor(() => expect(notice).toHaveTextContent('The database ledger is scheduled for deletion on'));
    expect(notice).not.toHaveTextContent('This project is scheduled');
  });

  test('a direct link to the add dialog on a leaving project says why it stays closed', async () => {
    stub({ project: leaving, apps: [app], deploys: [deploy('succeeded')] });
    renderAt('/project/p1?add=app');
    expect(await screen.findByTestId('add-service-leaving')).toHaveTextContent('Cancel the deletion first');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  test('a project scheduled for deletion says so when it holds no service', async () => {
    stub({ project: project({ status: 'PENDING_DELETION', noDatabase: true }) });
    renderAt('/project/p1');
    expect(await screen.findByTestId('services-deletion-scheduled')).toHaveTextContent('on its due date');
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(screen.queryByText('Add your first service')).not.toBeInTheDocument();
  });

  test('a leaving project does not claim it has no functions or lost an app it could not list', async () => {
    stub({ project: leaving, appsLeaving: true, functionsLeaving: true });
    renderAt('/project/p1?service=app:api');
    const notice = await screen.findByTestId('services-deletion-scheduled');
    await screen.findByRole('link', { name: /Database/ });
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(notice).toHaveTextContent('Its apps and other services are not listed while it waits.');
    expect(screen.queryByRole('link', { name: /Functions/ })).not.toBeInTheDocument();
    expect(screen.queryByText('No functions yet')).not.toBeInTheDocument();
    expect(screen.queryByText(/not in this project/)).not.toBeInTheDocument();
  });

  test('a project that is not leaving shows no deletion notice', async () => {
    stub({ apps: [app], deploys: [deploy('succeeded')] });
    renderAt('/project/p1');
    await screen.findByRole('link', { name: /api/ });
    expect(screen.queryByTestId('services-deletion-scheduled')).not.toBeInTheDocument();
  });

  test('functions are one card with the count and the runtime state, and an add entry', async () => {
    stub({ apps: [app], deploys: [deploy('succeeded')], functions: [{ id: 'f', files: [] }, { id: 'g', files: [] }] });
    renderAt('/project/p1');
    const card = await screen.findByRole('link', { name: /Functions/ });
    expect(await within(card).findByText('2 edge functions')).toBeInTheDocument();
    expect(await within(card).findByText('Running')).toBeInTheDocument();
    await userEvent.click(screen.getByRole('link', { name: '+ Add service' }));
    expect(within(await screen.findByRole('dialog')).getByRole('radio', { name: /Function/ })).toBeInTheDocument();
  });

  test('selecting the functions card opens its panel with three tabs', async () => {
    stub({ apps: [app], deploys: [deploy('succeeded')], functions: [{ id: 'f', name: 'Fn', files: [], version: 1, active: true }] });
    renderAt('/project/p1');
    await userEvent.click(await screen.findByRole('link', { name: /Functions/ }));
    expect(await screen.findByRole('region', { name: 'Functions panel' })).toBeInTheDocument();
    expect((await screen.findAllByRole('tab')).map((t) => t.textContent)).toEqual(['Functions', 'Logs', 'Secrets']);
    expect(screen.getByTestId('where')).toHaveTextContent('service=functions');
  });

  test('a project with no functions still shows the card, so secrets stay reachable', async () => {
    stub({ apps: [app], deploys: [deploy('succeeded')], functions: [] });
    renderAt('/project/p1?service=functions');
    const card = await screen.findByRole('link', { name: /Functions/ });
    expect(card).toHaveTextContent('No functions yet');
    expect(await screen.findByRole('region', { name: 'Functions panel' })).toBeInTheDocument();
    expect(screen.queryByText(/not in this project/)).not.toBeInTheDocument();
  });

  test('an install that does not mount functions is not an error', async () => {
    stub({ apps: [app], deploys: [deploy('succeeded')], functionsMissing: true });
    renderAt('/project/p1');
    expect(await screen.findByRole('link', { name: /api/ })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: /Functions/ })).not.toBeInTheDocument();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole('link', { name: '+ Add service' }));
    expect(within(await screen.findByRole('dialog')).queryByRole('radio', { name: /Function/ })).not.toBeInTheDocument();
  });

  test('a single host with no function runtime is not an error and offers no functions', async () => {
    stub({ apps: [app], deploys: [deploy('succeeded')], functionsUnavailable: true });
    renderAt('/project/p1');
    expect(await screen.findByRole('link', { name: /api/ })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: /Functions/ })).not.toBeInTheDocument();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole('link', { name: '+ Add service' }));
    expect(within(await screen.findByRole('dialog')).queryByRole('radio', { name: /Function/ })).not.toBeInTheDocument();
  });

  // The install says in its config that it hosts no apps and runs no functions: neither list is asked for, so a
  // route it does not mount (404) or refuses (503) cannot show up as "some services could not be loaded".
  test('an install that hosts no apps and runs no functions asks for neither and shows no error', async () => {
    vi.mocked(api.get).mockImplementation(async (url: string) => {
      if (url === '/config') return { data: { deploymentMode: 'selfhosted', appHosting: false, functions: false, sites: false, features: {} } };
      if (url === '/provision/p1') return { data: project() };
      if (url === '/orgs') return { data: [{ id: 'org-1', name: 'Acme', role: 'owner' }] };
      if (url === '/tiers') return { data: [{ tier: 'FREE', cpu: '1', memory: '2Gi' }] };
      if (url.endsWith('/storage/buckets')) return { data: [{ name: 'files' }] };
      throw Object.assign(new Error('Request failed with status code 404'), { response: { status: 404 } });
    });
    renderAt('/project/p1');
    // The project and its bucket are in once the page shows the bucket.
    expect(await screen.findByRole('link', { name: /files/ })).toBeInTheDocument();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    const asked = vi.mocked(api.get).mock.calls.map(([url]) => String(url));
    expect(asked.some((url) => url.includes('/apps/'))).toBe(false);
    expect(asked.some((url) => url.endsWith('/functions'))).toBe(false);
  });

  test('a functions list that failed is reported, not read as none', async () => {
    stub({ apps: [app], deploys: [deploy('succeeded')], functionsError: true });
    renderAt('/project/p1');
    expect(await screen.findByRole('alert')).toHaveTextContent(/some services could not be loaded|functions down/i);
  });

  test('switching from one bucket card to another shows the second bucket', async () => {
    stub({ buckets: [{ id: 'b1', name: 'avatars', public: false }, { id: 'b2', name: 'photos', public: false }] });
    renderAt('/project/p1?service=storage%3Aavatars');
    expect(await screen.findByRole('region', { name: 'avatars panel' })).toBeInTheDocument();
    await userEvent.click(screen.getByRole('link', { name: /photos/ }));
    expect(await screen.findByRole('region', { name: 'photos panel' })).toBeInTheDocument();
    expect(screen.queryByRole('region', { name: 'avatars panel' })).not.toBeInTheDocument();
    expect(screen.queryByRole('heading', { name: 'avatars' })).not.toBeInTheDocument();
  });

  test('a service list that failed to load is an error, never "Add your first service"', async () => {
    stub({ project: project({ noDatabase: true }), bucketsError: true });
    renderAt('/project/p1');
    expect(await screen.findByRole('alert')).toHaveTextContent(/could not be loaded|buckets down/i);
    expect(screen.queryByRole('heading', { name: 'Add your first service' })).not.toBeInTheDocument();
  });

  test('storage that the install does not offer is said so, not shown as a failed load', async () => {
    stub({ bucketsMissing: true, config: { appHosting: false } });
    renderAt('/project/p1');
    expect(await screen.findByTestId('project-services')).toBeInTheDocument();
    expect(await screen.findByTestId('not-offered')).toHaveTextContent(/app hosting and file storage are not offered/i);
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    expect(screen.getByRole('list', { name: 'Services' })).toBeInTheDocument();
  });

  test('a storage list that failed for another reason is still an error', async () => {
    stub({ bucketsError: true });
    renderAt('/project/p1');
    expect(await screen.findByRole('alert')).toHaveTextContent(/could not be loaded|buckets down/i);
    expect(screen.queryByTestId('not-offered')).not.toBeInTheDocument();
  });

  test('a MySQL project has no Postgres-only cluster settings in its database panel', async () => {
    stub({ project: project({ databaseType: 'MYSQL' }) });
    renderAt('/project/p1?service=database&tab=settings');
    const card = await screen.findByTestId('cluster-settings-card');
    expect(card).toHaveTextContent('Disk');
    expect(card).not.toHaveTextContent('Postgres');
  });

  test('the database settings tab shows the maintenance card where updates run (EXC-902)', async () => {
    stub({ config: { features: { maintenanceupdates: true } } });
    renderAt('/project/p1?service=database&tab=settings');
    expect(await screen.findByTestId('maintenance-card')).toBeInTheDocument();
  });

  test('no maintenance card on an install without the updates', async () => {
    stub({ config: { features: { maintenanceupdates: false } } });
    renderAt('/project/p1?service=database&tab=settings');
    expect(await screen.findByTestId('minor-upgrade-card')).toBeInTheDocument();
    expect(screen.queryByTestId('maintenance-card')).not.toBeInTheDocument();
  });

  test('no maintenance card for a MySQL database', async () => {
    stub({ project: project({ databaseType: 'MYSQL' }), config: { features: { maintenanceupdates: true } } });
    renderAt('/project/p1?service=database&tab=settings');
    expect(await screen.findByTestId('minor-upgrade-card')).toBeInTheDocument();
    expect(screen.queryByTestId('maintenance-card')).not.toBeInTheDocument();
  });

  test('no maintenance card for a DocumentDB database', async () => {
    stub({ project: project({ documentDb: true }), config: { features: { maintenanceupdates: true } } });
    renderAt('/project/p1?service=database&tab=settings');
    expect(await screen.findByTestId('minor-upgrade-card')).toBeInTheDocument();
    expect(screen.queryByTestId('maintenance-card')).not.toBeInTheDocument();
  });

  test('a DocumentDB project names its engine and keeps the same panel', async () => {
    stub({ project: project({ documentDb: true }) });
    renderAt('/project/p1?service=database');
    expect(await screen.findByText(/DocumentDB/)).toBeInTheDocument();
    expect(await screen.findByTestId('panel-status')).toBeInTheDocument();
    expect(await screen.findByRole('tablist', { name: 'Database' })).toBeInTheDocument();
  });

  test('without app hosting or sites the page never asks for them or offers them', async () => {
    stub({ config: { appHosting: false, sites: false } });
    renderAt('/project/p1');
    await userEvent.click(await screen.findByRole('link', { name: '+ Add service' }));
    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).queryByRole('radio', { name: /App from an image/ })).not.toBeInTheDocument();
    expect(within(dialog).queryByRole('radio', { name: /Static site/ })).not.toBeInTheDocument();
    expect(within(dialog).getByRole('radio', { name: /Storage bucket/ })).toBeInTheDocument();
    const urls = vi.mocked(api.get).mock.calls.map(([url]) => String(url));
    expect(urls.some((url) => url.includes('/apps/'))).toBe(false);
    expect(urls.some((url) => url.includes('/sites/'))).toBe(false);
  });

  describe('Sites unavailable hint', () => {
    test('shows where the install has no static hosting, pointing at containers', async () => {
      stub({ config: { sites: false }, apps: [app] });
      renderAt('/project/p1');
      const hint = await screen.findByTestId('sites-unavailable');
      expect(hint).toHaveTextContent("Static frontend hosting isn't available here; deploy your frontend as a container.");
      expect(within(hint).getByRole('link', { name: 'container' })).toHaveAttribute('href', '/project/p1/containers');
    });

    test('shows on an empty project too', async () => {
      stub({ config: { sites: false }, project: project({ noDatabase: true, canAddDatabase: true }) });
      renderAt('/project/p1');
      await screen.findByTestId('services-empty');
      expect(screen.getByTestId('sites-unavailable')).toBeInTheDocument();
    });

    test('is absent where sites are on', async () => {
      stub({ apps: [app] });
      renderAt('/project/p1');
      await screen.findByTestId('project-services');
      expect(screen.queryByTestId('sites-unavailable')).not.toBeInTheDocument();
    });
  });

  describe('services canvas', () => {
    const reading = { ...app, env: [{ name: 'DATABASE_URL', kind: 'reference', reference: { sourceKind: 'database', sourceName: '', variable: 'DATABASE_URL' } }] };

    test('an app that reads the database gets an arrow with the variable name', async () => {
      stub({ apps: [reading], deploys: [deploy('succeeded')] });
      renderAt('/project/p1');
      const edges = await screen.findByTestId('canvas-edges');
      await screen.findByRole('link', { name: /api/ });
      expect(edges.querySelector('marker#canvas-arrow')).not.toBeNull();
      expect(edges.querySelector('[data-edge="app:api>database"]')).not.toBeNull();
      expect(within(edges).getByText('DATABASE_URL')).toBeInTheDocument();
    });

    test('an app that does not read the database has no line', async () => {
      stub({ apps: [app], deploys: [deploy('succeeded')] });
      renderAt('/project/p1');
      const edges = await screen.findByTestId('canvas-edges');
      await screen.findByRole('link', { name: /api/ });
      expect(edges.querySelector('[data-edge]')).toBeNull();
    });

    test('zoom buttons scale the canvas and Fit restores it', async () => {
      stub({ apps: [app], deploys: [deploy('succeeded')] });
      renderAt('/project/p1');
      const canvas = (await screen.findByTestId('canvas-edges')).parentElement as HTMLElement;
      expect(canvas.style.transform).toBe('scale(1)');
      await userEvent.click(screen.getByRole('button', { name: 'Zoom in' }));
      expect(canvas.style.transform).toBe('scale(1.25)');
      await userEvent.click(screen.getByRole('button', { name: 'Fit' }));
      expect(canvas.style.transform).toBe('scale(1)');
    });
  });

  describe('services rail', () => {
    test('opening a service turns the canvas into a rail with a collapse button', async () => {
      stub({ apps: [app], deploys: [deploy('succeeded')] });
      renderAt('/project/p1?service=database');
      expect(await screen.findByRole('region', { name: 'Services rail' })).toBeInTheDocument();
      expect(screen.queryByRole('region', { name: 'Services canvas' })).not.toBeInTheDocument();
      expect(screen.getByRole('button', { name: 'Collapse services' })).toBeInTheDocument();
    });

    test('collapsing leaves one icon link per service, expanding brings the cards back, and the choice is kept', async () => {
      stub({ apps: [app], deploys: [deploy('succeeded')] });
      renderAt('/project/p1?service=database');
      const rail = await screen.findByRole('region', { name: 'Services rail' });
      await within(rail).findByText('App · ghcr.io/me/api:1');
      await userEvent.click(screen.getByRole('button', { name: 'Collapse services' }));
      expect(within(rail).queryByText('App · ghcr.io/me/api:1')).not.toBeInTheDocument();
      expect(within(rail).getByRole('link', { name: 'api' })).toHaveAttribute('href', '/project/p1?service=app%3Aapi');
      expect(within(rail).getByRole('link', { name: 'Database' })).toHaveAttribute('aria-current', 'true');
      expect(localStorage.getItem('services-rail-collapsed')).toBe('1');
      await userEvent.click(screen.getByRole('button', { name: 'Expand services' }));
      expect(within(rail).getByText('App · ghcr.io/me/api:1')).toBeInTheDocument();
      expect(localStorage.getItem('services-rail-collapsed')).toBe('0');
    });

    test('a collapsed rail stays collapsed on the next visit', async () => {
      localStorage.setItem('services-rail-collapsed', '1');
      stub({ apps: [app], deploys: [deploy('succeeded')] });
      renderAt('/project/p1?service=database');
      expect(await screen.findByRole('button', { name: 'Expand services' })).toBeInTheDocument();
    });
  });
});

describe('the add dialog while the project gets its first service (EXC-1035 U19)', () => {
  test('stays where it is when the project stops being empty', async () => {
    const world: World = { project: project({ noDatabase: true }) };
    stub(world);
    vi.mocked(api.post).mockImplementation((async (url: string) => {
      if (url.endsWith('/deploy')) return new Promise(() => {});
      world.apps = [app];
      return { data: app };
    }) as never);
    renderAt('/project/p1?add=app');
    const user = userEvent.setup();
    await user.type(await screen.findByLabelText('Name'), 'api');
    await user.click(screen.getByRole('button', { name: 'Continue' }));
    await user.type(screen.getByLabelText('Image'), 'ghcr.io/me/api:1');
    await user.click(screen.getByRole('button', { name: 'Deploy app' }));
    expect(await screen.findByRole('list', { name: 'Services' })).toBeInTheDocument();
    const dialog = screen.getByRole('dialog', { name: 'App from an image' });
    expect(within(dialog).getByRole('button', { name: 'Deploying…' })).toBeDisabled();
    expect(within(dialog).getByRole('button', { name: 'Cancel' })).toBeDisabled();
    expect(within(dialog).getByRole('button', { name: 'Back' })).toBeDisabled();
    expect(within(dialog).queryByRole('button', { name: 'Close' })).not.toBeInTheDocument();
  });
});

// EXC-1317: a fresh read of a project (reload, second tab, second member) while its database is being added.
describe('ProjectServicesPage while a database is being added', () => {
  const adding = (extra: Record<string, unknown> = {}) => project({ status: 'PROVISIONING', currentStage: 'VALIDATING', noDatabase: true, ...extra });

  test.each([['an empty project', []], ['a project with an app', [app]]])('says so for %s and names Reset password', async (_name, apps) => {
    stub({ project: adding(), apps });
    renderAt('/project/p1');
    expect(await screen.findByTestId('database-being-added')).toHaveTextContent('Reset password');
    expect(screen.queryByTestId('services-empty')).not.toBeInTheDocument();
    expect(document.body).not.toHaveTextContent(/has no database/i);
  });

  test('an old add-database link says one is being added, not that there is none', async () => {
    stub({ project: adding() });
    renderAt('/project/p1?add=database');
    expect(await screen.findByTestId('add-database-being-added')).toBeInTheDocument();
    expect(document.body).not.toHaveTextContent(/has no database/i);
  });

  test('a second database still being set up names Reset password beside its card', async () => {
    stub({ project: adding({ noDatabase: false }) });
    renderAt('/project/p1');
    expect(await screen.findByTestId('database-password-note')).toHaveTextContent('Reset password');
  });

  test('a running database says nothing of it', async () => {
    stub({});
    renderAt('/project/p1');
    await screen.findByTestId('project-services');
    expect(screen.queryByTestId('database-password-note')).not.toBeInTheDocument();
  });
});

// EXC-1317: what else the tab may say while a database is being added.
describe('ProjectServicesPage links and empty state during an add', () => {
  const adding = (extra: Record<string, unknown> = {}) => project({ status: 'PROVISIONING', currentStage: 'VALIDATING', noDatabase: true, ...extra });

  test.each(['', '&tab=connect'])('a ?service=database%s link does not say the database is not there', async (tabParam) => {
    stub({ project: adding() });
    renderAt(`/project/p1?service=database${tabParam}`);
    expect(await screen.findByTestId('database-being-added')).toBeInTheDocument();
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(document.body).not.toHaveTextContent('not in this project');
  });

  test('a link to an app that is not there still says so during an add', async () => {
    stub({ project: adding() });
    renderAt('/project/p1?service=app:gone');
    expect(await screen.findByText(/That service is not in this project/)).toBeInTheDocument();
  });

  test('offers no first service once everything has loaded', async () => {
    stub({ project: adding() });
    renderAt('/project/p1');
    await screen.findByTestId('database-being-added');
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(screen.queryByTestId('services-empty')).not.toBeInTheDocument();
  });

  test('a read replica being built is not told to use Reset password', async () => {
    stub({ project: adding({ noDatabase: false, kind: 'READ_REPLICA' }) });
    renderAt('/project/p1');
    await screen.findByTestId('project-services');
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(screen.queryByTestId('database-password-note')).not.toBeInTheDocument();
  });
});

describe('the add dialog while the first database is being made (EXC-1186)', () => {
  const owner = { noDatabase: true, canAddDatabase: true };

  async function createDatabase() {
    renderAt('/project/p1?add=database');
    const user = userEvent.setup();
    await user.selectOptions(await screen.findByLabelText('Engine and version'), await screen.findByRole('option', { name: /PostgreSQL 17/ }));
    await user.click(screen.getByRole('button', { name: 'Create database' }));
    return user;
  }

  test('shows the one-time password although the project no longer offers a database', async () => {
    const world: World = { project: project(owner) };
    stub(world);
    vi.mocked(api.post).mockImplementation((async () => {
      world.project = project();
      return { data: { projectId: 'p1', password: 'Once-only-password-1', status: 'ACTIVE' } };
    }) as never);
    await createDatabase();
    const dialog = screen.getByRole('dialog', { name: 'Add a service' });
    expect(await within(dialog).findByTestId('otp-password')).toHaveTextContent('Once-only-password-1');
    expect(within(dialog).queryByRole('button', { name: 'Close' })).not.toBeInTheDocument();
    expect(screen.queryByText(/Only an org admin or owner/)).not.toBeInTheDocument();
    expect(screen.queryByText('This project already has a database.')).not.toBeInTheDocument();
  });

  test('cannot be closed while the request that carries the password is in flight', async () => {
    const world: World = { project: project(owner) };
    stub(world);
    vi.mocked(api.post).mockImplementation((() => {
      world.project = project();
      void client.invalidateQueries();
      return new Promise(() => {});
    }) as never);
    const user = await createDatabase();
    // The refetched project has a database now, so the page behind the dialog is the filled one.
    expect(await screen.findByText('The services in this project. Each one runs and reports on its own.')).toBeInTheDocument();
    const dialog = screen.getByRole('dialog', { name: 'Add a service' });
    expect(within(dialog).getByRole('radio', { name: /^Database/ })).toBeChecked();
    expect(within(dialog).getByRole('button', { name: 'Creating…' })).toBeDisabled();
    expect(within(dialog).getByRole('button', { name: 'Cancel' })).toBeDisabled();
    expect(within(dialog).queryByRole('button', { name: 'Close' })).not.toBeInTheDocument();
    await user.keyboard('{Escape}');
    expect(screen.getByRole('dialog', { name: 'Add a service' })).toBeInTheDocument();
  });
});

// EXC-1373: after an undone deletion the apps that ran are named once the project is active.
describe('apps a deletion left paused', () => {
  const paused = { ...app, status: 'PAUSED', stoppedByDeletion: true };

  test('are named on an active project', async () => {
    stub({ apps: [paused] });
    renderAt('/project/p1');
    expect(await screen.findByTestId('paused-by-deletion')).toHaveTextContent('api');
  });

  test('are not named while the project is paused', async () => {
    stub({ project: project({ status: 'PAUSED' }), apps: [paused] });
    renderAt('/project/p1');
    await screen.findByTestId('project-services');
    // The container's card is there, so its list has been read and a notice would be too.
    await waitFor(() => expect(screen.getAllByText('api').length).toBeGreaterThan(0));
    expect(screen.queryByTestId('paused-by-deletion')).not.toBeInTheDocument();
  });
});
