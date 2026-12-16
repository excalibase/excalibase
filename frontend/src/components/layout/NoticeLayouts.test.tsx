import { beforeEach, describe, expect, test, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { PlatformLayout } from './PlatformLayout';
import { ProjectLayout } from './ProjectLayout';
import { StudioShell } from './v2/StudioShell';
import { ProjectShell } from './v2/ProjectShell';
import { api } from '../../api/client';
import { useAuthStore } from '../../stores/auth-store';

globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} };
Element.prototype.scrollIntoView ??= () => {};

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));

const NOTICE = { id: 'n1', text: 'Stock nginx images crash until 1.8.1 ships.', level: 'incident', endsAt: '2099-01-01T00:00:00Z' };

function answer(url: string, notice: unknown) {
  if (url === '/notices/active') return { data: { notice } };
  if (url === '/orgs') return { data: [{ id: 'org-1', name: 'Acme', slug: 'a', tier: 'FREE', ownerId: 'u1', role: 'owner' }] };
  if (url === '/provision') return { data: [] };
  if (url === '/projects') return Promise.resolve({ data: [] }) as never;
  return { data: { deploymentMode: 'cloud', features: { studio_v2: true } } };
}

function renderLayout(layout: 'platform' | 'project' | 'studio' | 'projectShell', notice: unknown) {
  useAuthStore.setState({ user: { id: 'u1', username: 'dev', email: 'd@e.test', role: 'user' }, isAuthenticated: true });
  vi.mocked(api.get).mockImplementation(((url: string) => Promise.resolve(answer(url, notice))) as never);
  const element = { platform: <PlatformLayout />, project: <ProjectLayout />, studio: <StudioShell />, projectShell: <ProjectShell /> }[layout];
  const path = layout === 'platform' || layout === 'studio' ? '/' : '/project/p1';
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path={path === '/' ? '/' : '/project/:projectId'} element={element}>
            <Route index element={<p>page body</p>} />
          </Route>
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

// The banner shows in the old layouts and in the studio_v2 ones.
describe.each(['platform', 'project', 'studio', 'projectShell'] as const)('the %s layout', (layout) => {
  beforeEach(() => vi.clearAllMocks());

  test('shows the open notice above the page', async () => {
    renderLayout(layout, NOTICE);
    expect(await screen.findByTestId('notice-bar')).toHaveTextContent('Stock nginx images crash until 1.8.1 ships.');
    expect(await screen.findByText('page body')).toBeInTheDocument();
  });

  test('shows no bar when there is no notice', async () => {
    renderLayout(layout, null);
    await screen.findByText('page body');
    expect(vi.mocked(api.get)).toHaveBeenCalledWith('/notices/active');
    await new Promise((resolve) => setTimeout(resolve, 30));
    expect(screen.queryByTestId('notice-bar')).toBeNull();
  });
});
