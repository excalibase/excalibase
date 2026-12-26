import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, within } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { ProjectTabs } from './ProjectBar';
import { projectPages } from './useProjectPages';
import { api } from '../../../api/client';
import { useAuthStore } from '../../../stores/auth-store';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn() } }));

const POSTGRES = { projectId: 'p1', projectName: 'Shop', orgId: 'org-1', tier: 'FREE', status: 'ACTIVE', databaseType: 'POSTGRESQL' };

function renderTabs(path: string, { role = 'owner', project = POSTGRES }: { role?: string; project?: Record<string, unknown> } = {}) {
  useAuthStore.setState({ user: { id: 'u1', username: 'dev', email: 'd@e.test', role: 'user' }, isAuthenticated: true });
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/orgs') return Promise.resolve({ data: [{ id: 'org-1', name: 'Acme', slug: 'a', tier: 'FREE', ownerId: 'u1', role }] }) as never;
    if (url === '/provision') return Promise.resolve({ data: [project] }) as never;
    if (url === '/projects') return Promise.resolve({ data: [] }) as never;
    if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', features: {} } }) as never;
    return Promise.resolve({ data: project }) as never;
  });
  return render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={[`/project/p1/${path}`]}>
        <Routes><Route path="/project/:projectId/*" element={<ProjectTabs />} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const hrefs = (nav: HTMLElement) => within(nav).getAllByRole('link').map((a) => a.getAttribute('href') ?? '');

// Pages a service's own panel or card on the canvas opens, and where.
const IN_A_PANEL = new Set([
  '', 'sql', 'schema', 'database/overview', 'database/tables', // database panel: Overview and Data
  'database/functions', 'database/extensions', 'database/roles', 'database/rls', 'database/triggers', 'database/indexes',
  'database/types', 'database/advisors', 'database/documents', 'database/mongo-users', // database panel: More
  'operations/backups', 'operations/snapshots', 'operations/migrations', // database panel: Backups and More
  'containers', 'sites', 'edge-functions', 'storage', // a card of its own
  'vault', // only staff can use it; the search finds it
]);

describe('ProjectTabs', () => {
  beforeEach(() => vi.clearAllMocks());

  test('every page of a project is one or two visible links away on a computer', async () => {
    const all = projectPages('p1', { appHosting: true, sites: true, postgres: true, platformStaff: false, projectAdmin: true, functions: true, storage: true }, true, {}, true)
      .map((page) => page.to.replace(/^\/project\/p1\/?/, ''));
    const seen = new Set<string>();
    const first = renderTabs('');
    await screen.findByRole('link', { name: 'Authentication' });
    const tabs = hrefs(screen.getByRole('navigation', { name: 'Project' }));
    first.unmount();
    for (const tab of tabs) {
      const path = tab.replace(/^\/project\/p1\/?/, '');
      seen.add(path);
      const view = renderTabs(path);
      await screen.findByRole('link', { name: 'Authentication' });
      const row = screen.queryByRole('navigation', { name: /pages$/ });
      if (row) hrefs(row).forEach((href) => seen.add(href.replace(/^\/project\/p1\/?/, '')));
      view.unmount();
    }
    expect(all.filter((page) => !seen.has(page) && !IN_A_PANEL.has(page))).toEqual([]);
  });

  test('app sign-in: the tab opens the users, and the settings are beside them', async () => {
    renderTabs('auth/users');
    const tab = await screen.findByRole('link', { name: 'Authentication' });
    expect(tab).toHaveAttribute('href', '/project/p1/auth/users');
    expect(tab).toHaveAttribute('aria-current', 'page');
    const row = await screen.findByRole('navigation', { name: 'Authentication pages' });
    expect(within(row).getAllByRole('link').map((a) => a.textContent)).toEqual(['Users', 'Settings']);
    expect(within(row).getByRole('link', { name: 'Users' })).toHaveAttribute('aria-current', 'page');
    expect(within(row).getByRole('link', { name: 'Settings' })).toHaveAttribute('href', '/project/p1/auth/settings');
  });

  test('a page beside the one its tab opens keeps that tab marked', async () => {
    renderTabs('monitoring/slow-queries');
    const row = await screen.findByRole('navigation', { name: 'Logs pages' });
    expect(within(row).getByRole('link', { name: 'Slow queries' })).toHaveAttribute('aria-current', 'page');
    const tabs = screen.getByRole('navigation', { name: 'Project' });
    expect(within(tabs).getByRole('link', { name: 'Logs' })).toHaveAttribute('aria-current', 'true');
  });

  test('API keys are beside the settings', async () => {
    renderTabs('settings');
    const row = await screen.findByRole('navigation', { name: 'Settings pages' });
    expect(within(row).getAllByRole('link').map((a) => a.textContent)).toEqual(['Settings', 'API Keys']);
  });

  test.each([
    ['MySQL', { ...POSTGRES, databaseType: 'MYSQL' }],
    ['no database', { ...POSTGRES, noDatabase: true }],
  ])('a project with %s has no Authentication tab', async (_, project) => {
    renderTabs('settings', { project });
    await screen.findByRole('navigation', { name: 'Settings pages' });
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(screen.queryByRole('link', { name: 'Authentication' })).not.toBeInTheDocument();
  });

  test('the services page has no second row', async () => {
    renderTabs('');
    await screen.findByRole('link', { name: 'Authentication' });
    expect(screen.queryByRole('navigation', { name: /pages$/ })).not.toBeInTheDocument();
  });
});
