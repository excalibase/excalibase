import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { ProjectShell } from './ProjectShell';
import { api } from '../../../api/client';
import { useAuthStore } from '../../../stores/auth-store';

globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} };
Element.prototype.scrollIntoView ??= () => {};

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const PROJECT = { projectId: 'p1', projectName: 'Reading list', orgId: 'org-1', tier: 'FREE', status: 'ACTIVE', databaseType: 'POSTGRESQL' };

// EXC-1060: a project's page carries the warning that its disk is filling, whichever page it is on.
describe('ProjectShell disk warning', () => {
  beforeEach(() => vi.clearAllMocks());

  test('shows the open disk warning above the project pages', async () => {
    useAuthStore.setState({ user: { id: 'u1', username: 'dev', email: 'd@e.test', role: 'user' }, isAuthenticated: true });
    vi.mocked(api.get).mockImplementation((url: string) => {
      if (url === '/alerts/project/p1') {
        return Promise.resolve({ data: [{ id: 'a1', projectId: 'p1', severity: 'CRITICAL', message: 'The database disk is 92% full', metric: 'disk.usage.90', timestamp: null, resolved: false }] }) as never;
      }
      if (url === '/orgs') return Promise.resolve({ data: [{ id: 'org-1', name: 'Acme', slug: 'a', tier: 'FREE', ownerId: 'u1', role: 'owner' }] }) as never;
      if (url === '/provision' || url === '/projects') return Promise.resolve({ data: url === '/projects' ? [] : [PROJECT] }) as never;
      if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', features: {} } }) as never;
      return Promise.resolve({ data: PROJECT }) as never;
    });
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
    expect(await screen.findByText('The database disk is 92% full')).toBeInTheDocument();
    expect(screen.getByText('settings page')).toBeInTheDocument();
  });
});
