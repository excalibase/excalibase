import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import type { ReactElement } from 'react';
import { NewProjectV2 } from './NewProjectV2';
import { AddDatabaseV2 } from './AddDatabaseV2';
import { NewContainerV2 } from './NewContainerV2';
import { NewSiteV2 } from './NewSiteV2';
import { AxiosError } from 'axios';
import { api } from '../../../api/client';
import { planBudget } from '../../../test/homeFixtures';
import { useAuthStore } from '../../../stores/auth-store';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const navigate = vi.fn();
vi.mock('react-router-dom', async () => {
  const actual = await vi.importActual<typeof import('react-router-dom')>('react-router-dom');
  return { ...actual, useNavigate: () => navigate };
});

const CATALOG = { documentDbRef: 'x', majors: [{ major: '14', available: true, documentDb: false }, { major: '16', available: true, documentDb: true }] };

interface World {
  orgRole?: string;
  config?: Record<string, unknown>;
  project?: Record<string, unknown>;
}

function serve(world: World = {}) {
  vi.mocked(api.get).mockImplementation((async (url: string) => {
    if (url === '/config') return { data: { deploymentMode: 'cloud', sites: true, appHosting: true, features: {}, ...world.config } };
    if (url === '/postgres/catalog') return { data: CATALOG };
    if (url === '/tiers') return { data: [] };
    if (url === '/orgs') return { data: [{ id: 'o1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: 'u1', role: world.orgRole ?? 'developer' }] };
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
  test('heading; the form refuses an empty name; a valid one is sent to the same route as v1', async () => {
    serve();
    vi.mocked(api.post).mockResolvedValue({ data: { projectId: 'p9' } } as never);
    const user = userEvent.setup();
    renderAt('/provision', '/provision', <NewProjectV2 />);
    await user.click(await screen.findByTestId('pg-version-16'));
    expect(h1('New project')).toBeInTheDocument();
    await user.click(screen.getByTestId('provision-submit'));
    expect(await screen.findByTestId('project-name-error')).toBeInTheDocument();
    expect(api.post).not.toHaveBeenCalled();
    await user.type(screen.getByLabelText('Project Name'), 'shop');
    await user.selectOptions(await screen.findByLabelText('Organization'), 'o1');
    await user.click(screen.getByTestId('provision-submit'));
    await waitFor(() => expect(vi.mocked(api.post).mock.calls[0][0]).toBe('/provision'));
    expect(vi.mocked(api.post).mock.calls[0][1]).toMatchObject({ projectName: 'shop', orgId: 'o1', databaseType: 'POSTGRESQL', postgresVersion: '16' });
    await waitFor(() => expect(navigate).toHaveBeenCalledWith('/project/p9'));
  });

  test('a server refusal is shown and nothing navigates', async () => {
    serve();
    vi.mocked(api.post).mockRejectedValue({ response: { status: 409, data: { error: 'project limit reached' } } });
    const user = userEvent.setup();
    renderAt('/provision', '/provision', <NewProjectV2 />);
    await user.click(await screen.findByTestId('pg-version-16'));
    await user.type(screen.getByLabelText('Project Name'), 'shop');
    await user.selectOptions(await screen.findByLabelText('Organization'), 'o1');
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
    await user.click(await screen.findByTestId('pg-version-16'));
    await user.selectOptions(await screen.findByLabelText('Organization'), 'o1');
    expect(await screen.findByText(/Left in your plan: 1.5 vCPU, 3 GiB memory, 15 GiB disk/)).toBeInTheDocument();
    await user.type(screen.getByLabelText('Project Name'), 'shop');
    await user.click(screen.getByTestId('provision-submit'));
    expect(await screen.findByTestId('provision-error')).toHaveTextContent(REFUSAL);
    expect(navigate).not.toHaveBeenCalled();
  });
});

describe('AddDatabaseV2', () => {
  const route = '/project/:projectId/database/add';

  test('heading and the same request as v1', async () => {
    serve({ project: { noDatabase: true, canAddDatabase: true, status: 'ACTIVE' } });
    vi.mocked(api.post).mockResolvedValue({ status: 202, data: { projectId: 'p1', status: 'PROVISIONING', noDatabase: true } } as never);
    const user = userEvent.setup();
    renderAt('/project/p1/database/add', route, <AddDatabaseV2 />);
    await user.click(await screen.findByTestId('pg-version-16'));
    expect(h1('Add a database')).toBeInTheDocument();
    await user.click(screen.getByTestId('add-database-submit'));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/provision/p1/database',
      { databaseType: 'POSTGRESQL', postgresVersion: '16', documentDb: false }, { headers: { Prefer: 'respond-async' } }));
    expect(navigate).toHaveBeenCalledWith('/project/p1');
  });

  test('a project that already has a database says so, under the heading', async () => {
    serve({ project: { noDatabase: false } });
    renderAt('/project/p1/database/add', route, <AddDatabaseV2 />);
    expect(await screen.findByTestId('add-database-has-one')).toBeInTheDocument();
    expect(h1('Add a database')).toBeInTheDocument();
  });

  test('a member who cannot add one is told so', async () => {
    serve({ project: { noDatabase: true, canAddDatabase: false } });
    renderAt('/project/p1/database/add', route, <AddDatabaseV2 />);
    expect(await screen.findByTestId('add-database-not-allowed')).toBeInTheDocument();
  });
});

describe('NewContainerV2', () => {
  const route = '/project/:projectId/containers/new';

  test('heading and the container form', async () => {
    serve();
    renderAt('/project/p1/containers/new', route, <NewContainerV2 />);
    expect(await screen.findByRole('button', { name: 'Create container' })).toBeInTheDocument();
    expect(h1('New container')).toBeInTheDocument();
    const levels = screen.getAllByRole('heading').map((heading) => Number(heading.tagName.slice(1)));
    levels.forEach((level, at) => expect(level, `headings ${levels.join(',')}`).toBeLessThanOrEqual(at === 0 ? 1 : levels[at - 1] + 1));
  });

  test('says so when hosting is off, and offers no form', async () => {
    serve({ config: { appHosting: false } });
    renderAt('/project/p1/containers/new', route, <NewContainerV2 />);
    expect(await screen.findByTestId('containers-unavailable')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Create container' })).not.toBeInTheDocument();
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
