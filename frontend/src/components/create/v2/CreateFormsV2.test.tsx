import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import type { ReactElement } from 'react';
import { NewProjectV2 } from './NewProjectV2';
import { NewSiteV2 } from './NewSiteV2';
import { AxiosError } from 'axios';
import { api } from '../../../api/client';
import { planBudget } from '../../../test/homeFixtures';
import { useAuthStore } from '../../../stores/auth-store';
import { useOrgSelection } from '../../../stores/org-selection';
import { mayLeave, useHeldSecret } from '../../../stores/held-secret';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const navigate = vi.fn();
vi.mock('react-router-dom', async () => {
  const actual = await vi.importActual<typeof import('react-router-dom')>('react-router-dom');
  return { ...actual, useNavigate: () => navigate };
});

const CATALOG = { documentDbRef: 'x', majors: [{ major: '14', available: true, documentDb: false }, { major: '16', available: true, documentDb: true }, { major: '17', available: false, documentDb: true }] };

interface World {
  tiers?: unknown[];
  twoOrgs?: boolean;
  orgRole?: string;
  config?: Record<string, unknown>;
  project?: Record<string, unknown>;
}

function serve(world: World = {}) {
  vi.mocked(api.get).mockImplementation((async (url: string) => {
    if (url === '/config') return { data: { deploymentMode: 'cloud', sites: true, appHosting: true, features: {}, ...world.config } };
    if (url === '/postgres/catalog') return { data: CATALOG };
    if (url === '/tiers') return { data: world.tiers ?? [] };
    if (url === '/orgs') {
      const acme = { id: 'o1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: 'u1', role: world.orgRole ?? 'developer' };
      return { data: world.twoOrgs ? [acme, { ...acme, id: 'o2', name: 'Beta', slug: 'beta' }] : [acme] };
    }
    if (url === '/provision/p1') return { data: { projectId: 'p1', orgId: 'o1', tier: 'FREE', databaseName: 'app', ...world.project } };
    if (url.startsWith('/projects/p1/sites')) return { data: [] };
    if (url === '/orgs/o1/plan-budget') return { data: planBudget() };
    throw new Error(`unexpected GET ${url}`);
  }) as never);
}

function renderAt(path: string, route: string, element: ReactElement) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <Routes><Route path={route} element={element} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

// One heading only: the v1 title is not repeated under the v2 one. Call it once the form has loaded,
// since the v1 title is part of the form and an early check would pass without it.
const h1 = (name: string) => {
  expect(screen.getAllByRole('heading', { name })).toHaveLength(1);
  return screen.getByRole('heading', { level: 1, name });
};

beforeEach(() => {
  vi.clearAllMocks();
  useAuthStore.setState({ user: { id: '1', username: 'u', email: 'u@test.com', role: 'user' } as never });
});

describe('NewProjectV2', () => {
  test('marks the serverless choice as experimental where the form offers it, and offers neither where it does not', async () => {
    serve({ config: { serverless: true } });
    const first = renderAt('/provision', '/provision', <NewProjectV2 />);
    expect(await screen.findByTestId('provision-serverless')).toBeInTheDocument();
    expect(screen.getByTestId('serverless-experimental-badge')).toHaveTextContent('Experimental');
    first.unmount();

    serve();
    renderAt('/provision', '/provision', <NewProjectV2 />);
    await screen.findByLabelText('Postgres version');
    expect(screen.queryByTestId('provision-serverless')).not.toBeInTheDocument();
    expect(screen.queryByTestId('serverless-experimental-badge')).not.toBeInTheDocument();
  });

  const pick = (user: ReturnType<typeof userEvent.setup>, name: string) => user.click(screen.getByRole('radio', { name }));

  test('heading; the form refuses an empty name; a valid one is sent to the same route as v1', async () => {
    serve();
    vi.mocked(api.post).mockResolvedValue({ data: { projectId: 'p9' } } as never);
    const user = userEvent.setup();
    renderAt('/provision', '/provision', <NewProjectV2 />);
    await user.selectOptions(await screen.findByLabelText('Postgres version'), '16');
    expect(h1('New project')).toBeInTheDocument();
    await pick(user, 'Postgres');
    await user.click(screen.getByTestId('provision-submit'));
    expect(await screen.findByTestId('project-name-error')).toBeInTheDocument();
    expect(api.post).not.toHaveBeenCalled();
    await user.type(screen.getByLabelText('Project name'), 'shop');
    await user.click(screen.getByTestId('provision-submit'));
    await waitFor(() => expect(vi.mocked(api.post).mock.calls[0][0]).toBe('/provision'));
    expect(vi.mocked(api.post).mock.calls[0][1]).toMatchObject({ projectName: 'shop', orgId: 'o1', databaseType: 'POSTGRESQL', postgresVersion: '16' });
    await waitFor(() => expect(navigate).toHaveBeenCalledWith('/project/p9'));
  });

  test('the six starting points of the canvas, Postgres chosen first, and only supported versions are listed', async () => {
    serve({ config: { mysql: true } });
    renderAt('/provision', '/provision', <NewProjectV2 />);
    const version = await screen.findByLabelText('Postgres version');
    expect(screen.getByRole('radio', { name: 'Postgres' })).toBeChecked();
    for (const name of ['Empty project', 'Postgres', 'MySQL Alpha', 'DocumentDB', 'Deploy an image Alpha', 'Static site']) {
      expect(screen.getByRole('radio', { name })).toBeInTheDocument();
    }
    expect(within(version).getAllByRole('option').map((o) => o.textContent)).toEqual(['Choose a version', '14', '16', '17 · Not published yet']);
    expect(within(version).getByRole('option', { name: '17 · Not published yet' })).toBeDisabled();
    expect(within(version).getByRole('option', { name: '16' })).toBeEnabled();
  });

  test('MySQL is marked Alpha on its card, with the sentence tied to the radio; Postgres is not', async () => {
    serve({ config: { mysql: true } });
    renderAt('/provision', '/provision', <NewProjectV2 />);
    await screen.findByLabelText('Postgres version');
    const radio = await screen.findByRole('radio', { name: 'MySQL Alpha' });
    expect(radio).toHaveAccessibleDescription('MySQL is in alpha, an early stage. Things can change, so do not keep important data in it yet. For production, we recommend Postgres. After one very large change, you can restore to a moment before it or to a backup taken after it.');
    expect(within(radio.closest('label')!).getByText('Alpha')).toBeVisible();
    expect(within(screen.getByRole('radio', { name: 'Postgres' }).closest('label')!).queryByText(/^(Alpha|Beta)$/)).toBeNull();
  });

  test('DocumentDB is said to be permanent, on its card and on the Postgres card; its versions are only those that carry it', async () => {
    serve();
    const user = userEvent.setup();
    renderAt('/provision', '/provision', <NewProjectV2 />);
    await screen.findByLabelText('Postgres version');
    expect(screen.getByText(/cannot be added later/)).toBeInTheDocument();
    await pick(user, 'DocumentDB');
    expect(screen.getByText(/cannot be added later/)).toBeInTheDocument();
    const docs = within(await screen.findByLabelText('Postgres version for DocumentDB'));
    expect(docs.getAllByRole('option').map((o) => o.textContent)).toEqual(['Choose a version', '16', '17 · Not published yet']);
    await pick(user, 'Empty project');
    expect(screen.queryByText(/cannot be added later/)).not.toBeInTheDocument();
  });

  test('where the plan allows more copies, each count says what it means', async () => {
    serve({ config: { features: { dbha: true } }, tiers: [{ tier: 'FREE', maxCopies: 3, cpu: '0.5', memory: '512Mi', storageSize: '5Gi', instances: 1, backupEnabled: true }] });
    const user = userEvent.setup();
    renderAt('/provision', '/provision', <NewProjectV2 />);
    const copies = await screen.findByTestId('provision-copies');
    expect(screen.getByText(/one copy, no standby/)).toBeInTheDocument();
    await user.selectOptions(copies, '3');
    expect(screen.getByText(/two standbys, no acknowledged write lost on failover/)).toBeInTheDocument();
    expect(screen.getByText(/counts against the plan/)).toBeInTheDocument();
  });

  test('the one-time database password is held: leaving asks first, and Done releases it', async () => {
    serve();
    vi.mocked(api.post).mockResolvedValue({ data: { projectId: 'p9', password: 'one-time-secret-value' } } as never);
    const user = userEvent.setup();
    renderAt('/provision', '/provision', <NewProjectV2 />);
    await user.selectOptions(await screen.findByLabelText('Postgres version'), '16');
    await user.type(screen.getByLabelText('Project name'), 'shop');
    expect(useHeldSecret.getState().holders).toEqual([]);
    await user.click(screen.getByTestId('provision-submit'));
    await waitFor(() => expect(useHeldSecret.getState().holders).toContain('db-password'));
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false);
    expect(mayLeave()).toBe(false);
    expect(confirm).toHaveBeenCalledOnce();
    confirm.mockRestore();
    await user.click(await screen.findByRole('button', { name: /saved|done|continue/i }));
    await user.click(screen.getByRole('button', { name: 'Close anyway' }));
    await waitFor(() => expect(useHeldSecret.getState().holders).toEqual([]));
  });

  test('Postgres without a chosen version is refused with the reason, nothing is sent', async () => {
    serve();
    const user = userEvent.setup();
    renderAt('/provision', '/provision', <NewProjectV2 />);
    await screen.findByLabelText('Postgres version');
    await user.type(screen.getByLabelText('Project name'), 'shop');
    await user.click(screen.getByTestId('provision-submit'));
    expect(await screen.findByTestId('version-error')).toHaveTextContent(/postgresql version/i);
    expect(api.post).not.toHaveBeenCalled();
  });

  test('an empty project is created without a database', async () => {
    serve();
    vi.mocked(api.post).mockResolvedValue({ data: { projectId: 'p2' } } as never);
    const user = userEvent.setup();
    renderAt('/provision', '/provision', <NewProjectV2 />);
    await screen.findByLabelText('Postgres version');
    await pick(user, 'Empty project');
    expect(screen.queryByLabelText('Postgres version')).not.toBeInTheDocument();
    await user.type(screen.getByLabelText('Project name'), 'blank');
    await user.click(screen.getByTestId('provision-submit'));
    await waitFor(() => expect(vi.mocked(api.post).mock.calls[0][1]).toEqual({ projectName: 'blank', orgId: 'o1', noDatabase: true }));
    await waitFor(() => expect(navigate).toHaveBeenCalledWith('/project/p2'));
  });

  test('Deploy an image creates an empty project and lands on its Add app dialog; Static site on Add site', async () => {
    serve();
    vi.mocked(api.post).mockResolvedValue({ data: { projectId: 'p3' } } as never);
    const user = userEvent.setup();
    renderAt('/provision', '/provision', <NewProjectV2 />);
    await screen.findByLabelText('Postgres version');
    await pick(user, 'Deploy an image Alpha');
    await user.type(screen.getByLabelText('Project name'), 'img');
    await user.click(screen.getByTestId('provision-submit'));
    await waitFor(() => expect(vi.mocked(api.post).mock.calls[0][1]).toEqual({ projectName: 'img', orgId: 'o1', noDatabase: true }));
    await waitFor(() => expect(navigate).toHaveBeenCalledWith('/project/p3/containers/new'));
    navigate.mockClear();
    await pick(user, 'Static site');
    await user.click(screen.getByTestId('provision-submit'));
    await waitFor(() => expect(navigate).toHaveBeenCalledWith('/project/p3/sites/new'));
  });

  test('image and site starts are not offered where the install has no app hosting or sites', async () => {
    serve({ config: { appHosting: false, sites: false } });
    renderAt('/provision', '/provision', <NewProjectV2 />);
    await screen.findByLabelText('Postgres version');
    expect(screen.queryByRole('radio', { name: 'Deploy an image Alpha' })).not.toBeInTheDocument();
    expect(screen.queryByRole('radio', { name: 'Static site' })).not.toBeInTheDocument();
  });

  test('the password is held while the request that makes it is in flight, but an empty project holds nothing', async () => {
    serve();
    vi.mocked(api.post).mockReturnValue(new Promise(() => {}) as never);
    const user = userEvent.setup();
    renderAt('/provision', '/provision', <NewProjectV2 />);
    await screen.findByLabelText('Postgres version');
    await pick(user, 'Empty project');
    await user.type(screen.getByLabelText('Project name'), 'blank');
    await user.click(screen.getByTestId('provision-submit'));
    await waitFor(() => expect(api.post).toHaveBeenCalled());
    expect(useHeldSecret.getState().holders).toEqual([]);
    await pick(user, 'Postgres');
    await user.selectOptions(screen.getByLabelText('Postgres version'), '16');
    await user.click(screen.getByTestId('provision-submit'));
    await waitFor(() => expect(useHeldSecret.getState().holders).toContain('db-password'));
  });

  test('Static site says its New site form opens next, and Deploy an image its Add app dialog', async () => {
    serve();
    const user = userEvent.setup();
    renderAt('/provision', '/provision', <NewProjectV2 />);
    await screen.findByLabelText('Postgres version');
    await pick(user, 'Static site');
    expect(screen.getByText(/then the New site form opens/)).toBeInTheDocument();
    expect(screen.queryByText(/Add site dialog/)).not.toBeInTheDocument();
    await pick(user, 'Deploy an image Alpha');
    expect(screen.getByText(/then the Add app dialog opens/)).toBeInTheDocument();
  });

  test('the plan summary names the organization and plan of the org the project goes to', async () => {
    serve();
    renderAt('/provision', '/provision', <NewProjectV2 />);
    const summary = await screen.findByRole('complementary', { name: 'Plan summary' });
    await waitFor(() => expect(within(summary).getByText('Acme')).toBeInTheDocument());
    expect(within(summary).getByText('Free')).toBeInTheDocument();
  });

  test('with several organizations the project goes to the one chosen in the top bar, and the summary can change it', async () => {
    serve({ twoOrgs: true });
    vi.mocked(api.post).mockResolvedValue({ data: { projectId: 'p5' } } as never);
    useOrgSelection.setState({ orgId: 'o2' });
    const user = userEvent.setup();
    renderAt('/provision', '/provision', <NewProjectV2 />);
    const org = await screen.findByLabelText('Organization');
    await waitFor(() => expect(org).toHaveValue('o2'));
    await user.selectOptions(await screen.findByLabelText('Postgres version'), '16');
    await user.type(screen.getByLabelText('Project name'), 'two');
    await user.click(screen.getByTestId('provision-submit'));
    await waitFor(() => expect(vi.mocked(api.post).mock.calls[0][1]).toMatchObject({ orgId: 'o2' }));
    useOrgSelection.setState({ orgId: null });
  });

  test('a server refusal is shown and nothing navigates', async () => {
    serve();
    vi.mocked(api.post).mockRejectedValue({ response: { status: 409, data: { error: 'project limit reached' } } });
    const user = userEvent.setup();
    renderAt('/provision', '/provision', <NewProjectV2 />);
    await user.selectOptions(await screen.findByLabelText('Postgres version'), '16');
    await user.type(screen.getByLabelText('Project name'), 'shop');
    await user.click(screen.getByTestId('provision-submit'));
    expect(await screen.findByTestId('provision-error')).toHaveTextContent('project limit reached');
    expect(navigate).not.toHaveBeenCalled();
  });
});

describe('NewProjectV2 and the plan budget', () => {
  const REFUSAL = 'plan budget exceeded: this needs 0.50 vCPU more CPU but only 0.00 vCPU is left (your plan allows 2.00 vCPU)';

  test('names what is left in the plan and shows the budget refusal inline', async () => {
    serve({ config: { features: { planbudget: true } } });
    vi.mocked(api.post).mockRejectedValue(new AxiosError('x', 'ERR_BAD_REQUEST', undefined, undefined,
      { status: 409, data: { code: 'plan_budget_exceeded', error: REFUSAL, status: 409 } } as never));
    const user = userEvent.setup();
    renderAt('/provision', '/provision', <NewProjectV2 />);
    await user.selectOptions(await screen.findByLabelText('Postgres version'), '16');
    expect(await screen.findByText(/Left in your plan: 1.5 vCPU, 3 GiB memory, 15 GiB disk/)).toBeInTheDocument();
    await user.type(screen.getByLabelText('Project name'), 'shop');
    await user.click(screen.getByTestId('provision-submit'));
    expect(await screen.findByTestId('provision-error')).toHaveTextContent(REFUSAL);
    expect(navigate).not.toHaveBeenCalled();
  });
});

describe('NewSiteV2', () => {
  const route = '/project/:projectId/sites/new';

  test('heading; a bad name is refused before sending; a good one creates the site and opens it', async () => {
    serve();
    vi.mocked(api.post).mockResolvedValue({ data: { id: 's1', name: 'shop' } } as never);
    const user = userEvent.setup();
    renderAt('/project/p1/sites/new', route, <NewSiteV2 />);
    const name = await screen.findByTestId('site-name');
    expect(h1('New site')).toBeInTheDocument();
    await user.type(name, 'My_Site');
    expect(screen.getByTestId('site-name-error')).toBeInTheDocument();
    expect(screen.getByTestId('site-create')).toBeDisabled();
    await user.clear(name);
    await user.type(name, 'shop');
    await user.click(screen.getByTestId('site-create'));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/projects/p1/sites/', { name: 'shop', spaFallback: true }));
    expect(navigate).toHaveBeenCalledWith('/project/p1/sites/s1');
  });

  test('a viewer is told it takes the developer role and gets no form', async () => {
    serve({ orgRole: 'viewer' });
    renderAt('/project/p1/sites/new', route, <NewSiteV2 />);
    expect(await screen.findByTestId('site-create-not-allowed')).toBeInTheDocument();
    expect(screen.queryByTestId('site-name')).not.toBeInTheDocument();
  });
});

describe('New project with DocumentDB and no version (EXC-1035 U17)', () => {
  test('says the version to choose is a Postgres version', async () => {
    serve();
    const user = userEvent.setup();
    renderAt('/provision', '/provision', <NewProjectV2 />);
    await screen.findByLabelText('Postgres version');
    await user.click(screen.getByRole('radio', { name: 'DocumentDB' }));
    expect(screen.getByText('Postgres version')).toBeInTheDocument();
    await user.type(screen.getByLabelText('Project name'), 'docs');
    await user.click(screen.getByTestId('provision-submit'));
    expect(await screen.findByTestId('version-error')).toHaveTextContent('Choose a Postgres version for DocumentDB.');
    expect(api.post).not.toHaveBeenCalled();
  });
});
