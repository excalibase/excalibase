import { describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router';
import { SitePanel } from './SitePanel';
import { api } from '../../../api/client';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), delete: vi.fn() } }));
vi.mock('../../../hooks/useProjectRole', () => ({ useProjectRole: () => ({ canDevelop: false, canAdmin: false, isLoading: false }) }));
vi.mock('./site/SiteSettingsTab', () => ({ SiteSettingsTab: () => null }));

describe('SitePanel, shown again', () => {
  test('the deploys tab reads the site again, so a build that ended meanwhile is shown live', async () => {
    let deploys: unknown[] = [];
    vi.mocked(api.get).mockImplementation(async (url: string) => {
      if (url.endsWith('/deploys')) return { data: deploys } as never;
      if (url.endsWith('/sites/s1')) return { data: { id: 's1', name: 'web', hostname: 'web.example.test', url: 'https://web.example.test' } } as never;
      return { data: [] } as never;
    });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 60_000 } } });
    const panel = (tab: string) => (
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <SitePanel projectId="p1" siteId="s1" tab={tab} onTab={() => {}} onClose={() => {}} />
        </MemoryRouter>
      </QueryClientProvider>
    );
    const view = render(panel('deploys'));
    await screen.findByText(/Nothing is live yet/);

    view.rerender(panel('settings'));
    deploys = [{ id: 'd1', status: 'ACTIVE', live: true, createdAt: '2026-01-01T00:00:00Z' }];
    view.rerender(panel('deploys'));

    expect(await screen.findByText(/Serving the deploy from/)).toBeInTheDocument();
  });
});
