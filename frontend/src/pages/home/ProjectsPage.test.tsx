import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen, within, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { ProjectsPage } from './ProjectsPage';
import { api } from '../../api/client';
import { mountWith, project } from '../../test/homeFixtures';

vi.mock('../../hooks/useProjectRole', async (original) => (await import('../../test/projectRole')).asOwner(original));

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));

const rowsOf = () => screen.getAllByRole('row').slice(1);

beforeEach(() => {
  vi.clearAllMocks();
  localStorage.clear();
});

describe('Projects page', () => {
  test('lists name and id, what each project contains, its status and an action', async () => {
    mountWith({
      projects: [
        project('p-read', { projectName: 'Reading list', postgresVersion: '16', lastSeenAt: '2026-11-20T00:00:00Z' }),
        project('p-idle', { projectName: 'mcp-test', status: 'PAUSED', pauseReason: 'idle_7d' }),
        project('p-empty', { noDatabase: true }),
        project('foreign', { orgId: 'org-other' }),
      ],
      apps: { 'p-read': [{ id: 'a1', name: 'api', status: 'ACTIVE' }] },
    }, <ProjectsPage />);
    expect(await screen.findByText('1–3 of 3')).toBeInTheDocument();
    await waitFor(() => expect(screen.getByText('Postgres 16 + 1 app')).toBeInTheDocument());
    const [first] = rowsOf();
    expect(within(first).getByRole('link', { name: /^Reading list/ })).toHaveAttribute('href', '/project/p-read');
    expect(within(first).getByText('p-read')).toBeInTheDocument();
    expect(within(first).getByText('Running')).toBeInTheDocument();
    expect(within(first).getByRole('link', { name: 'Open Reading list' })).toHaveAttribute('href', '/project/p-read');
    expect(screen.getByText('Paused · idle')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Resume mcp-test' })).toBeInTheDocument();
    expect(screen.getAllByRole('row').find((r) => r.textContent?.includes('p-empty'))).toHaveTextContent('No services yet');
    expect(screen.getByRole('link', { name: 'Add service p-empty' })).toBeInTheDocument();
    expect(screen.queryByText(/foreign/)).not.toBeInTheDocument();
  });

  // EXC-1550
  test('a project scheduled for deletion shows its date and the way back; brought back it is an ordinary row', async () => {
    const leaving = project('p1', { projectName: 'shop', status: 'PENDING_DELETION', deletionDueAt: '2026-12-08T12:00:00Z' });
    const page = mountWith({ projects: [leaving] }, <ProjectsPage />);
    expect(await screen.findByRole('row', { name: /shop/ })).toHaveTextContent(/Scheduled for deletion · .*2026/);
    expect(screen.getByRole('link', { name: 'Cancel deletion shop' })).toHaveAttribute('href', '/project/p1/settings');
    page.unmount();
    mountWith({ projects: [{ ...leaving, status: 'PAUSED', deletionDueAt: undefined }] }, <ProjectsPage />);
    expect(await screen.findByRole('row', { name: /shop/ })).toHaveTextContent('Paused');
    expect(screen.getByRole('button', { name: 'Resume shop' })).toBeInTheDocument();
    expect(screen.queryByText(/Scheduled for deletion ·/)).not.toBeInTheDocument();
  });

  test('a project whose removal has begun is not in the list, with and without a failed step', async () => {
    const holder = (id: string, name: string, status: string) => ({ id, orgId: 'org-1', name, status: 'ACTIVE', createdAt: '2026-10-01T00:00:00Z', services: [{ kind: 'database', id: name, name: 'main', status }] });
    mountWith({
      projects: [
        project('blog'), project('shop', { status: 'DELETING' }),
        project('old-shop', { status: 'DELETING', deletionError: 'the deletion did not complete' }),
      ],
      containers: [holder('c0', 'blog', 'ACTIVE'), holder('c1', 'shop', 'DELETING'), holder('c2', 'old-shop', 'DELETING')],
    }, <ProjectsPage />);
    expect(await screen.findByText('1–1 of 1')).toBeInTheDocument();
    expect(within(await screen.findByTestId('container-links')).getByRole('link')).toHaveTextContent('blog');
    expect(screen.queryByText(/shop/)).not.toBeInTheDocument();
  });

  test('a MySQL project is marked Alpha beside the engine, others are not', async () => {
    mountWith({
      projects: [project('shop', { databaseType: 'MYSQL', postgresVersion: undefined, mysqlVersion: '8.4.10' }), project('plain', { postgresVersion: '16' })],
      apps: { shop: [{ id: 'a1', name: 'api', status: 'ACTIVE' }] },
    }, <ProjectsPage />);
    await waitFor(() => expect(screen.getByRole('row', { name: /shop/ })).toHaveTextContent('MySQL 8.4.10 Alpha + 1 app Alpha'));
    expect(screen.getByRole('row', { name: /plain/ })).not.toHaveTextContent('Beta');
  });

  test('the apps of a project are marked Alpha; a site and Postgres are not', async () => {
    mountWith({
      projects: [project('web', { postgresVersion: '16' })],
      apps: { web: [{ id: 'a1', name: 'api', status: 'ACTIVE' }] },
      sites: { web: [{ id: 's1', name: 'blog' }] },
    }, <ProjectsPage />);
    await waitFor(() => expect(screen.getByRole('row', { name: /web/ })).toHaveTextContent('Postgres 16 + 1 app Alpha + 1 site'));
    expect(screen.getAllByText('Alpha')).toHaveLength(1);
    expect(screen.queryByText('Beta')).toBeNull();
  });

  test('filters by name, status and what the project contains', async () => {
    mountWith({
      projects: [project('alpha'), project('beta', { status: 'PAUSED' }), project('gamma')],
      sites: { gamma: [{ id: 's1', name: 'blog' }] },
    }, <ProjectsPage />);
    await screen.findByText('1–3 of 3');
    await screen.findByText('Postgres + 1 site');
    await userEvent.selectOptions(screen.getByRole('combobox', { name: 'Status' }), 'paused');
    expect(rowsOf()).toHaveLength(1);
    expect(within(rowsOf()[0]).getByText('beta')).toBeInTheDocument();
    await userEvent.selectOptions(screen.getByRole('combobox', { name: 'Status' }), '');
    await userEvent.selectOptions(screen.getByRole('combobox', { name: 'Contains' }), 'site');
    expect(rowsOf()).toHaveLength(1);
    expect(within(rowsOf()[0]).getByText('gamma')).toBeInTheDocument();
    await userEvent.selectOptions(screen.getByRole('combobox', { name: 'Contains' }), '');
    await userEvent.type(screen.getByRole('searchbox'), 'alp');
    expect(rowsOf()).toHaveLength(1);
  });

  test('a project whose first database is being added is under Database, not Nothing yet (EXC-1317)', async () => {
    mountWith({ projects: [project('adding', { noDatabase: true, status: 'PROVISIONING' }), project('bare', { noDatabase: true })] }, <ProjectsPage />);
    await screen.findByText('Database being added');
    await screen.findByText('Empty project');
    await userEvent.selectOptions(screen.getByRole('combobox', { name: 'Contains' }), 'database');
    expect(rowsOf()).toHaveLength(1);
    expect(within(rowsOf()[0]).getByText('adding')).toBeInTheDocument();
    await userEvent.selectOptions(screen.getByRole('combobox', { name: 'Contains' }), 'none');
    expect(rowsOf()).toHaveLength(1);
    expect(within(rowsOf()[0]).getByText('bare')).toBeInTheDocument();
  });

  test('sorts by a column and pages ten at a time', async () => {
    const many = Array.from({ length: 12 }, (_, i) => project(`proj-${String(i).padStart(2, '0')}`, { lastSeenAt: `2026-11-${String(i + 1).padStart(2, '0')}T00:00:00Z` }));
    mountWith({ projects: many }, <ProjectsPage />);
    expect(await screen.findByText('1–10 of 12')).toBeInTheDocument();
    expect(within(rowsOf()[0]).getByText('proj-11')).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Next page' }));
    expect(screen.getByText('11–12 of 12')).toBeInTheDocument();
    expect(rowsOf()).toHaveLength(2);
    await userEvent.click(screen.getByRole('button', { name: 'Previous page' }));
    await userEvent.click(screen.getByRole('button', { name: 'Project' }));
    expect(within(rowsOf()[0]).getByText('proj-00')).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Project' }));
    expect(within(rowsOf()[0]).getByText('proj-11')).toBeInTheDocument();
  });

  test('Resume calls the project resume flow', async () => {
    vi.mocked(api.post).mockResolvedValue({ status: 200, data: { projectId: 'p1', status: 'ACTIVE' } } as never);
    mountWith({ projects: [project('p1', { status: 'PAUSED' })] }, <ProjectsPage />);
    await userEvent.click(await screen.findByRole('button', { name: 'Resume p1' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/provision/p1/resume', undefined, expect.anything()));
  });

  test('a failed load is an error, not "no projects"', async () => {
    mountWith({ projects: [], failProjects: true }, <ProjectsPage />);
    expect(await screen.findByRole('alert')).toHaveTextContent(/do not have access/i);
    expect(screen.queryByText(/no projects yet/i)).not.toBeInTheDocument();
  });

  test('no projects shows the empty state and the pause and delete note', async () => {
    mountWith({ projects: [] }, <ProjectsPage />);
    expect(await screen.findByText(/no projects yet/i)).toBeInTheDocument();
    expect((await screen.findAllByRole('link', { name: /new project/i }))[0]).toHaveAttribute('href', '/provision');
    expect(screen.getByText(/A paused project keeps its data/)).toHaveTextContent("Still counted in your usage: the database's disk; running apps, until you pause each one; the functions runtime, if the project has one.");
    expect(screen.queryByText(/costs nothing/)).not.toBeInTheDocument();
  });

  test('uses no cluster wording', async () => {
    mountWith({ projects: [project('p1')] }, <ProjectsPage />);
    await screen.findByText('1–1 of 1');
    expect(document.body.textContent).not.toMatch(/pod|namespace|kubernetes|k8s/i);
  });

  test('with app hosting and sites off a project counts none of them instead of waiting for them', async () => {
    mountWith({ projects: [project('alpha')], config: { appHosting: false, sites: false } }, <ProjectsPage />);
    await screen.findByText('1–1 of 1');
    await waitFor(() => expect(within(rowsOf()[0]).getByText('Postgres')).toBeInTheDocument());
    expect(screen.queryByText('…')).not.toBeInTheDocument();
  });

  test('an apps list that could not be read says so, distinct from none', async () => {
    mountWith({ projects: [project('alpha')], failApps: ['alpha'] }, <ProjectsPage />);
    await screen.findByText('1–1 of 1');
    await waitFor(() => expect(within(rowsOf()[0]).getByText(/apps unavailable/)).toBeInTheDocument());
  });

  test('while loading there is a busy status and no "0 projects" count', async () => {
    mountWith({ projects: [], hangProjects: true }, <ProjectsPage />);
    expect(await screen.findByRole('status')).toHaveTextContent(/loading/i);
    expect(screen.queryByText(/0 projects/)).not.toBeInTheDocument();
  });

  test('after a failed load there is no "0 projects" count either', async () => {
    mountWith({ projects: [], failProjects: true }, <ProjectsPage />);
    expect(await screen.findByRole('alert')).toBeInTheDocument();
    expect(screen.queryByText(/0 projects/)).not.toBeInTheDocument();
  });

  test('shows each project\'s plan and filters by it', async () => {
    mountWith({ projects: [project('alpha'), project('beta', { tier: 'STANDARD' })] }, <ProjectsPage />);
    await screen.findByText('1–2 of 2');
    expect(screen.getByRole('columnheader', { name: /plan/i })).toBeInTheDocument();
    expect(within(rowsOf().find((r) => r.textContent?.includes('beta'))!).getByText('Standard')).toBeInTheDocument();
    await userEvent.selectOptions(screen.getByRole('combobox', { name: 'Plan' }), 'STANDARD');
    expect(rowsOf()).toHaveLength(1);
    expect(within(rowsOf()[0]).getByText('beta')).toBeInTheDocument();
  });

  describe('while a project changes state', () => {
    const listCalls = () => vi.mocked(api.get).mock.calls.filter(([url]) => url === '/provision').length;

    // The status the control plane reports now; a test changes it as the operator would.
    let status = 'ACTIVE';
    const mountPolling = (initial: string) => {
      status = initial;
      const backend = { get projects() { return [project('p-wake', { projectName: 'Wake', status })]; } };
      mountWith(backend, <ProjectsPage />);
    };

    test('refetches the list until the project shows Running', async () => {
      vi.useFakeTimers({ shouldAdvanceTime: true });
      try {
        mountPolling('RESUMING');
        await waitFor(() => expect(rowsOf()[0]).toHaveTextContent('Resuming'));
        status = 'ACTIVE';
        await vi.advanceTimersByTimeAsync(10_000);
        await waitFor(() => expect(rowsOf()[0]).toHaveTextContent('Running'));
        const settled = listCalls();
        await vi.advanceTimersByTimeAsync(30_000);
        expect(listCalls()).toBe(settled);
      } finally {
        vi.useRealTimers();
      }
    });

    test('stops refetching once nothing is changing', async () => {
      vi.useFakeTimers({ shouldAdvanceTime: true });
      try {
        mountPolling('ACTIVE');
        await waitFor(() => expect(rowsOf()[0]).toHaveTextContent('Running'));
        const before = listCalls();
        await vi.advanceTimersByTimeAsync(30_000);
        expect(listCalls()).toBe(before);
      } finally {
        vi.useRealTimers();
      }
    });
  });
});
