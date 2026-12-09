import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { api } from '../api/client';
import { DatabaseRequired } from './DatabaseRequired';
import { PROJECT_NAV, visibleNavItems } from './layout/navigation';

vi.mock('../api/client', () => ({ api: { get: vi.fn() } }));

// EXC-655: the advisors check MySQL too.
const MYSQL_PROJECT = { projectId: 'p-my', orgId: 'o', databaseType: 'MYSQL', status: 'ACTIVE', currentStage: 'COMPLETED' };

function renderAdvisorsRoute() {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/provision/p-my') return Promise.resolve({ data: MYSQL_PROJECT } as never);
    if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', features: {} } } as never);
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/project/p-my/database/advisors']}>
        <Routes>
          <Route path="/project/:projectId/database/advisors" element={<DatabaseRequired mysql />}>
            <Route index element={<p>advisors page</p>} />
          </Route>
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const databaseItems = PROJECT_NAV.find((section) => section.key === 'database')?.children ?? [];

describe('Advisors on a MySQL project', () => {
  beforeEach(() => vi.clearAllMocks());

  test('the navigation lists Advisors on either engine', () => {
    expect(visibleNavItems(databaseItems, false, false, {}).map((item) => item.label)).toContain('Advisors');
    expect(visibleNavItems(databaseItems, false, true, {}).map((item) => item.label)).toContain('Advisors');
  });

  test('the page opens on MySQL', async () => {
    renderAdvisorsRoute();
    expect(await screen.findByText('advisors page')).toBeInTheDocument();
  });
});
