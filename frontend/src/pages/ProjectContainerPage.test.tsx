import { useHeldSecret } from '../stores/held-secret';
import { describe, test, expect, beforeEach, afterEach, vi } from 'vitest';
import { render, screen, waitFor, fireEvent, act } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { ProjectContainerPage } from './ProjectContainerPage';
import { api } from '../api/client';
import { useAuthStore } from '../stores/auth-store';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const SECRET = 'S3cret-owner-pw';
const base = { id: 'prj-1', orgId: 'o1', name: 'shop', status: 'ACTIVE', namespace: 'o1-prj-1', createdAt: '2026-12-01T00:00:00Z' };
const app = { kind: 'app', id: 'app-1', name: 'web', status: 'ACTIVE' };
const db = (status: string) => ({ kind: 'database', id: 'db-1', name: 'main', status });

interface World {
  singleHost?: boolean;
  features: Record<string, boolean>;
  role: string;
  container: Record<string, unknown>;
  instances?: Record<string, unknown>[];
  apps?: Record<string, unknown>[];
  // The install hosts apps unless a test says otherwise.
  appHosting?: boolean;
  // How the apps list answers: normally, never, or with an error.
  appsCall?: 'pending' | 'fails';
}

let world: World;

function install() {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', singleHost: world.singleHost === true, appHosting: world.appHosting !== false, features: world.features } } as never);
    if (url === '/projects') return Promise.resolve({ data: [world.container] } as never);
    if (url === '/provision') return Promise.resolve({ data: world.instances ?? [] } as never);
    if (url === '/projects/db-1/apps/' && world.appsCall === 'pending') return new Promise(() => undefined) as never;
    if (url === '/projects/db-1/apps/' && world.appsCall === 'fails') return Promise.reject(new Error('refused'));
    if (url === '/projects/db-2/apps/') return Promise.resolve({ data: [] } as never);
    if (url === '/projects/db-1/apps/') return Promise.resolve({ data: world.apps ?? [] } as never);
    if (url === '/orgs') return Promise.resolve({ data: [{ id: 'o1', name: 'Org', slug: 'o', ownerId: 'u9', tier: 'FREE', role: world.role }] } as never);
    if (url === '/postgres/catalog' || url.includes('catalog')) return Promise.resolve({ data: { majors: [{ major: '17', available: true, documentDb: false }] } } as never);
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });
}

function renderPage(address = '/projects/prj-1') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[address]}>
        <Routes>
          <Route path="/projects/:projectId" element={<ProjectContainerPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('ProjectContainerPage', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    localStorage.clear();
    useAuthStore.setState({ user: { id: 'u1', role: 'user' } } as never);
    world = { features: {}, role: 'owner', container: { ...base, services: [app, db('ACTIVE')] } };
    install();
  });
  afterEach(() => vi.useRealTimers());

  test.each(['viewer', 'developer'])('a %s reads that they cannot add a database only once the server has said so (EXC-1562)', async (role) => {
    world.role = role;
    let answer: (value: unknown) => void = () => undefined;
    const usual = vi.mocked(api.get).getMockImplementation()!;
    vi.mocked(api.get).mockImplementation((url: string) => (url === '/projects/prj-1/access/' ? new Promise((resolve) => { answer = resolve; }) as never : usual(url)));
    renderPage();
    const add = await screen.findByRole('button', { name: 'Add database' });
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/projects/prj-1/access/'));
    expect(add).toBeDisabled();
    expect(screen.queryByText(/only an owner or admin can add a database/i)).toBeNull();
    await act(async () => answer({ data: { role, canDelete: true, canAdminister: false } }));
    expect(await screen.findByText(/only an owner or admin can add a database/i)).toBeInTheDocument();
    expect(add).toBeDisabled();
  });

  test('lists the services, databases first, with type and status', async () => {
    renderPage();
    const rows = await screen.findAllByTestId('service-row');
    expect(rows).toHaveLength(2);
    expect(rows[0]).toHaveTextContent('main');
    expect(rows[0]).toHaveTextContent('Database');
    expect(rows[0]).toHaveTextContent('Active');
    expect(rows[1]).toHaveTextContent('web');
    expect(rows[1]).toHaveTextContent('App');
  });

  test.each([['DOWN', 'Down'], ['UNKNOWN', 'Unknown']])('a database the server reads as %s is not shown as Active (EXC-1202)', async (databaseState, label) => {
    world.container = { ...base, services: [{ ...db('ACTIVE'), databaseState }] };
    renderPage();
    const [row] = await screen.findAllByTestId('service-row');
    expect(row).toHaveTextContent(label);
    expect(row).not.toHaveTextContent('Active');
  });

  test('an app row is marked Alpha, a database row is not', async () => {
    world.container = { ...base, services: [db('ACTIVE'), app] };
    renderPage();
    const rows = await screen.findAllByTestId('service-row');
    expect(rows[0]).not.toHaveTextContent(/Alpha|Beta/);
    expect(rows[1]).toHaveTextContent('AppAlpha');
  });

  test('a database scheduled for deletion says so in words, not as Pending_deletion', async () => {
    world.container = { ...base, services: [db('PENDING_DELETION')] };
    renderPage();
    const row = await screen.findByTestId('service-row');
    expect(row).toHaveTextContent('Scheduled for deletion');
    expect(row).not.toHaveTextContent(/pending_deletion/i);
  });

  test('a status the page has no words for is spaced and capitalised, with no underscore', async () => {
    world.container = { ...base, services: [db('SOME_NEW_STATE')] };
    renderPage();
    const row = await screen.findByTestId('service-row');
    expect(row).toHaveTextContent('Some new state');
    expect(row).not.toHaveTextContent('_');
  });

  test('a project without a database says so and shows no running database', async () => {
    world.container = { ...base, services: [app, { ...db('NO_DATABASE'), noDatabase: true }] };
    renderPage();
    const rows = await screen.findAllByTestId('service-row');
    expect(rows).toHaveLength(1);
    expect(rows[0]).toHaveTextContent('web');
    expect(screen.getByText('This project has no database.')).toBeInTheDocument();
  });

  test.each([
    ['PROVISIONING', 'Provisioning'],
    ['FAILED', 'Failed'],
    ['PENDING_DELETION', 'Scheduled for deletion'],
  ])('shows the database of a project made without one while it is %s', async (status, words) => {
    world.container = { ...base, services: [{ ...db(status), noDatabase: true }] };
    renderPage();
    expect(await screen.findByTestId('service-row')).toHaveTextContent(words);
    expect(screen.queryByText('This project has no database.')).not.toBeInTheDocument();
  });

  // EXC-1317
  test.each([
    ['the first database', [{ ...db('PROVISIONING'), noDatabase: true }]],
    ['a second database', [db('ACTIVE'), { ...db('PROVISIONING'), id: 'db-2', name: 'ledger' }]],
    ['one added while another is deleted', [db('DELETING'), { ...db('PROVISIONING'), id: 'db-2', name: 'ledger' }]],
  ])('names Reset password while %s is being added, to a member with read rights too', async (_name, services) => {
    world.role = 'viewer';
    world.container = { ...base, services };
    renderPage();
    expect(await screen.findByTestId('database-password-note')).toHaveTextContent('an owner or admin can use Reset password');
    expect(screen.queryByText('This project has no database.')).not.toBeInTheDocument();
  });

  test('names no password while only a read replica is being built', async () => {
    world.container = { ...base, services: [db('ACTIVE'), { ...db('PROVISIONING'), id: 'db-2', name: 'copy' }] };
    world.instances = [{ projectId: 'db-2', kind: 'READ_REPLICA' }];
    renderPage();
    await screen.findAllByTestId('service-row');
    await waitFor(() => expect(screen.queryByTestId('database-password-note')).not.toBeInTheDocument());
  });

  test('names no password once every database is running', async () => {
    renderPage();
    await screen.findAllByTestId('service-row');
    expect(screen.queryByTestId('database-password-note')).not.toBeInTheDocument();
  });

  test('goes on polling a project made without a database until its database is there', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    world.container = { ...base, services: [{ ...db('PROVISIONING'), noDatabase: true }] };
    renderPage();
    expect(await screen.findByTestId('service-row')).toHaveTextContent('Provisioning');
    world.container = { ...base, services: [db('ACTIVE')] };
    await act(async () => { await vi.advanceTimersByTimeAsync(3500); });
    await waitFor(() => expect(screen.getByTestId('service-row')).toHaveTextContent('Active'));
  });

  test('links a database to the existing database page', async () => {
    renderPage();
    const link = await screen.findByRole('link', { name: 'main' });
    expect(link).toHaveAttribute('href', '/project/db-1');
  });


  test('an owner sees an enabled Add database button', async () => {
    renderPage();
    expect(await screen.findByRole('button', { name: /add database/i })).toBeEnabled();
  });

  // EXC-946: the known single-host gap is said where the owner decides to add the second database.
  describe('adding a second database', () => {
    const openForm = async () => {
      renderPage();
      fireEvent.click(await screen.findByRole('button', { name: /add database/i }));
      await screen.findByTestId('add-database-form');
    };

    test('on a single host with more than one database allowed, the form says the databases share one network', async () => {
      world.singleHost = true;
      world.features = {};
      await openForm();
      expect(await screen.findByTestId('single-host-gap')).toHaveTextContent(/share one network/);
    });

    test('on Kubernetes the form does not say it', async () => {
      world.features = {};
      await openForm();
      expect(screen.queryByTestId('single-host-gap')).toBeNull();
    });


    test('the second database is named: the form asks for it, and the add sends it', async () => {
      world.features = {};
      vi.mocked(api.post).mockResolvedValue({ data: { projectId: 'db-2', status: 'PROVISIONING', password: SECRET } } as never);
      await openForm();
      fireEvent.click(await screen.findByTestId('pg-version-17'));
      const submit = await screen.findByTestId('add-database-submit');
      expect(submit).toBeDisabled();
      fireEvent.change(await screen.findByTestId('add-database-name'), { target: { value: 'ledger' } });
      expect(submit).toBeEnabled();
      fireEvent.click(submit);
      await screen.findByTestId('one-time-password-panel');
      expect(api.post).toHaveBeenCalledWith('/projects/prj-1/databases', expect.objectContaining({ projectName: 'ledger' }), expect.anything());
    });

    test('the first database of a project is not asked for a name', async () => {
      world.features = {};
      world.container = { ...base, services: [app] };
      await openForm();
      await screen.findByTestId('pg-version-17');
      expect(screen.queryByTestId('add-database-name')).toBeNull();
    });

    test('the first database of a project is not told of a gap', async () => {
      world.singleHost = true;
      world.features = {};
      world.container = { ...base, services: [app] };
      await openForm();
      expect(screen.queryByTestId('single-host-gap')).toBeNull();
    });
  });

  test('a developer cannot add: disabled with the reason', async () => {
    world.role = 'developer';
    renderPage();
    await screen.findAllByTestId('service-row');
    const button = await screen.findByRole('button', { name: /add database/i });
    expect(button).toBeDisabled();
    expect(screen.getByText(/only an owner or admin can add a database/i)).toBeInTheDocument();
  });

  test('a platform admin who is only a developer in the org cannot add either', async () => {
    useAuthStore.setState({ user: { id: 'u1', role: 'platform_admin' } } as never);
    world.role = 'developer';
    renderPage();
    await screen.findAllByTestId('service-row');
    expect(await screen.findByRole('button', { name: /add database/i })).toBeDisabled();
  });

  test('shows the one-time password once, never stores it, and clears it on done', async () => {
    const setItem = vi.spyOn(Storage.prototype, 'setItem');
    const log = vi.spyOn(console, 'log');
    vi.mocked(api.post).mockResolvedValue({ data: { projectId: 'db-2', status: 'PROVISIONING', password: SECRET } } as never);
    renderPage();
    fireEvent.click(await screen.findByRole('button', { name: /add database/i }));
    fireEvent.click(await screen.findByTestId('pg-version-17'));
    fireEvent.change(await screen.findByTestId('add-database-name'), { target: { value: 'orders' } });
    fireEvent.click(await screen.findByTestId('add-database-submit'));
    expect(await screen.findByTestId('one-time-password-panel')).toBeInTheDocument();
    expect(useHeldSecret.getState().holders).toContain('one-time-password');
    expect(screen.getByTestId('otp-password')).toHaveTextContent(SECRET);
    expect(screen.getByText(/will not be shown again/i)).toBeInTheDocument();
    expect(api.post).toHaveBeenCalledWith('/projects/prj-1/databases', expect.objectContaining({ databaseType: 'POSTGRESQL', postgresVersion: '17' }), { headers: { Prefer: 'respond-async' } });
    expect(JSON.stringify(setItem.mock.calls)).not.toContain(SECRET);
    expect(JSON.stringify(Object.entries(localStorage))).not.toContain(SECRET);
    expect(globalThis.location.href).not.toContain(SECRET);
    expect(JSON.stringify(log.mock.calls)).not.toContain(SECRET);
    fireEvent.click(screen.getByRole('button', { name: /saved it/i }));
    fireEvent.click(screen.getByRole('button', { name: 'Close anyway' }));
    await waitFor(() => expect(screen.queryByText(SECRET)).toBeNull());
  });

  test('polls while a database is PROVISIONING and stops when it is ready', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    world.container = { ...base, services: [db('PROVISIONING')] };
    renderPage();
    expect(await screen.findByTestId('service-row')).toHaveTextContent('Provisioning');
    world.container = { ...base, services: [db('ACTIVE')] };
    await act(async () => { await vi.advanceTimersByTimeAsync(3500); });
    await waitFor(() => expect(screen.getByTestId('service-row')).toHaveTextContent('Active'));
    const calls = vi.mocked(api.get).mock.calls.filter(([url]) => url === '/projects').length;
    await act(async () => { await vi.advanceTimersByTimeAsync(10000); });
    expect(vi.mocked(api.get).mock.calls.filter(([url]) => url === '/projects')).toHaveLength(calls);
  });

  test('a failed add with only its kind never advises deleting the project', async () => {
    world.container = { ...base, services: [], addFailure: { kind: 'timeout', at: '2026-12-02T00:00:00Z' } };
    renderPage();
    const alert = await screen.findByTestId('add-failure');
    expect(alert).toHaveTextContent('Try adding it again');
    expect(alert).not.toHaveTextContent(/delete/i);
  });

  test('shows why the last add failed', async () => {
    world.container = { ...base, services: [], addFailure: { kind: 'no_capacity', message: 'There is no room to run it right now.', at: '2026-12-02T00:00:00Z' } };
    renderPage();
    expect(await screen.findByTestId('add-failure')).toHaveTextContent('There is no room to run it right now.');
  });

  test('a refused add shows the server message and no password panel', async () => {
    vi.mocked(api.post).mockRejectedValue({ response: { data: { error: 'insufficient org role' } } });
    renderPage();
    fireEvent.click(await screen.findByRole('button', { name: /add database/i }));
    fireEvent.click(await screen.findByTestId('pg-version-17'));
    fireEvent.change(await screen.findByTestId('add-database-name'), { target: { value: 'orders' } });
    fireEvent.click(await screen.findByTestId('add-database-submit'));
    expect(await screen.findByRole('alert')).toBeInTheDocument();
    expect(screen.queryByTestId('one-time-password-panel')).toBeNull();
  });

  describe('with more than one database per project', () => {
    const ledger = { kind: 'database', id: 'db-2', name: 'ledger', status: 'ACTIVE' };
    const reads = (sourceName: string) => ({ name: 'URL', kind: 'reference', reference: { sourceKind: 'database', sourceName, variable: 'DATABASE_URL' } });
    beforeEach(() => {
      world.features = {};
      world.container = { ...base, services: [db('ACTIVE'), ledger, app] };
      world.instances = [{ projectId: 'db-1', databaseName: 'shop_db' }, { projectId: 'db-2', databaseName: 'ledger_db' }];
      world.apps = [{ id: 'app-1', name: 'web', env: [reads('ledger_db')] }, { id: 'app-2', name: 'api', env: [reads('shop_db'), reads('ledger_db')] }];
    });

    test('names each database and the apps that read it', async () => {
      renderPage();
      const shop = await screen.findByTestId('database-apps-db-1');
      await waitFor(() => expect(shop).toHaveTextContent('Read by api'));
      expect(shop).toHaveTextContent('shop_db');
      const ledgerRow = screen.getByTestId('database-apps-db-2');
      expect(ledgerRow).toHaveTextContent('ledger_db');
      expect(ledgerRow).toHaveTextContent('Read by web, api');
    });

    test('while the apps are being read the line says so', async () => {
      world.appsCall = 'pending';
      renderPage();
      expect(await screen.findByTestId('database-apps-db-2')).toHaveTextContent('Reading apps...');
      await waitFor(() => expect(api.get).toHaveBeenCalledWith('/projects/db-1/apps/'));
      expect(screen.getByTestId('database-apps-db-2')).toHaveTextContent('Reading apps...');
    });

    test('when the apps list is refused the line says the apps could not be read, not Reading apps forever', async () => {
      world.appsCall = 'fails';
      renderPage();
      await waitFor(() => expect(screen.getByTestId('database-apps-db-2')).toHaveTextContent('Apps could not be read'));
      expect(screen.queryByText('Reading apps...')).toBeNull();
    });

    test('says so when no app reads a database', async () => {
      world.apps = [];
      renderPage();
      await waitFor(async () => expect(await screen.findByTestId('database-apps-db-2')).toHaveTextContent('No app reads it yet'));
    });

    // Where the install hosts no apps its apps route answers 404: no app reads a database, and the page never waits on one.
    test('with app hosting off no app reads a database and none is asked for', async () => {
      world.appHosting = false;
      renderPage();
      await waitFor(async () => expect(await screen.findByTestId('database-apps-db-2')).toHaveTextContent('No app reads it yet'));
      expect(screen.queryByText('Reading apps...')).toBeNull();
      expect(api.get).not.toHaveBeenCalledWith('/projects/db-1/apps/');
    });

  });
});

describe('arriving from Add a service (EXC-1214)', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    useAuthStore.setState({ user: { id: 'u1', role: 'user' } } as never);
    world = { features: {}, role: 'owner', container: { ...base, services: [db('ACTIVE')] } };
    install();
  });

  test('the add form is open', async () => {
    renderPage('/projects/prj-1?add=database');
    expect(await screen.findByTestId('add-database-form')).toBeInTheDocument();
  });

  test('a member who may not add sees why, and no form', async () => {
    world.role = 'developer';
    renderPage('/projects/prj-1?add=database');
    expect(await screen.findByText('Only an owner or admin can add a database.')).toBeInTheDocument();
    expect(screen.queryByTestId('add-database-form')).not.toBeInTheDocument();
  });
});
