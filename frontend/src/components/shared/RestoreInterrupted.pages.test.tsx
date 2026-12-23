import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, within } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { api } from '../../api/client';
import { useAuthStore } from '../../stores/auth-store';
import { mountWith, project } from '../../test/homeFixtures';
import { plane, renderTab, resetPlane, settle } from '../services/v2/dbTabTestKit';
import { ProjectShell } from '../layout/v2/ProjectShell';
import { ProjectsPage } from '../../pages/home/ProjectsPage';
import { ProjectServicesPage } from '../../pages/ProjectServicesPage';
import { SettingsV2 } from '../project/v2/settings/SettingsV2';

globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} };
Element.prototype.scrollIntoView ??= () => {};

vi.mock('../../hooks/useProjectRole', async (original) => (await import('../../test/projectRole')).asOwner(original));
vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const SENTENCE = "the restore replacing this project's database was interrupted; restore again from Backups — the backup taken just before the restore holds the data as it was";
const INTERRUPTED = { status: 'RESTORING', currentStep: 'RESTORE_INTERRUPTED', failureMessage: SENTENCE };

beforeEach(() => {
  resetPlane();
  localStorage.clear();
});

describe('EXC-1171 on whole pages', () => {
  test('the project shell carries the notice above whichever page is open', async () => {
    useAuthStore.setState({ user: { id: 'u1', username: 'dev', email: 'd@e.test', role: 'user' }, isAuthenticated: true });
    const row = project('p1', INTERRUPTED);
    vi.mocked(api.get).mockImplementation(((url: string) => {
      if (url === '/provision') return Promise.resolve({ data: [row] });
      if (url === '/provision/p1') return Promise.resolve({ data: row });
      if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', features: {} } });
      return Promise.resolve({ data: [] });
    }) as never);
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <MemoryRouter initialEntries={['/project/p1/settings']}>
          <Routes>
            <Route path="/project/:projectId" element={<ProjectShell />}>
              <Route path="settings" element={<p>settings page</p>} />
            </Route>
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    );
    expect(await screen.findByText(SENTENCE)).toBeInTheDocument();
    expect(screen.getByText('settings page')).toBeInTheDocument();
  });

  test('Projects shows the sentence and the way to Backups beside the list', async () => {
    mountWith({ projects: [project('p1', { ...INTERRUPTED, projectName: 'shop' }), project('p2')] }, <ProjectsPage />);
    const notice = await screen.findByRole('alert');
    expect(notice).toHaveTextContent('shop');
    expect(notice).toHaveTextContent(SENTENCE);
    expect(within(notice).getByRole('link', { name: 'Open Backups' })).toHaveAttribute('href', '/project/p1/operations/backups');
    expect(screen.getByText('Restore interrupted')).toBeInTheDocument();
    expect(screen.queryByText('Restoring')).toBeNull();
  });

  test('the Services page drops the "being restored" line the other reads answer', async () => {
    const refused = Object.assign(new Error('x'), { response: { status: 409, data: { error: 'project is being restored' } } });
    vi.mocked(api.get).mockImplementation((async (url: string) => {
      if (url === '/config') return { data: { deploymentMode: 'cloud', appHosting: true, sites: true, features: {} } };
      if (url === '/orgs') return { data: [{ id: 'org-1', name: 'Acme', role: 'owner' }] };
      if (url === '/provision/p1') return { data: project('p1', INTERRUPTED) };
      if (url === '/tiers') return { data: [] };
      throw refused;
    }) as never);
    renderTab(<ProjectServicesPage />, '/project/p1');
    await screen.findByTestId('project-services');
    await settle();
    expect(screen.queryByText('project is being restored')).toBeNull();
  });

  test('Settings leaves out the cards that only answer "being restored" and keeps delete', async () => {
    plane.routes['/provision/p1'] = project('p1', { ...INTERRUPTED, backupEnabled: true, postgresVersion: '17' });
    renderTab(<SettingsV2 />, '/project/p1');
    await screen.findByTestId('delete-project-btn');
    await settle();
    for (const gone of ['Connection details could not be loaded.', 'From the internet', 'Major version upgrade', 'Upgrade to newest patch']) {
      expect(screen.queryByRole('heading', { name: gone })).toBeNull();
      expect(screen.queryByText(gone)).toBeNull();
    }
  });
});
