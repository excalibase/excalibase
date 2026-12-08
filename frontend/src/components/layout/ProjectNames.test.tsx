import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { ProjectSwitcher } from './ProjectSwitcher';
import { api } from '../../api/client';

vi.mock('../../api/client', () => ({ api: { get: vi.fn() } }));

const service = (id: string, name: string) => ({ kind: 'database', id, name, status: 'ACTIVE' });
let services: ReturnType<typeof service>[];
let multi: boolean;

function install() {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/config')
      return Promise.resolve({
        data: {
          deploymentMode: 'cloud',
          features: { projectcontainers: true, multidatabase: multi },
        },
      } as never);
    if (url === '/projects')
      return Promise.resolve({
        data: [
          {
            id: 'prj-1',
            orgId: 'o',
            name: 'shop',
            status: 'ACTIVE',
            namespace: 'n',
            createdAt: 'x',
            services,
          },
        ],
      } as never);
    if (url === '/provision')
      return Promise.resolve({
        data: [
          { projectId: 'db-1', databaseName: 'shop_db' },
          { projectId: 'db-2', databaseName: 'ledger_db' },
        ],
      } as never);
    return Promise.resolve({ data: [] } as never);
  });
}

function show() {
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <MemoryRouter initialEntries={['/project/db-2']}>
        <Routes>
          <Route path="/project/:projectId" element={<ProjectSwitcher />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('the open database is named beside its id', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    multi = true;
    services = [service('db-1', 'shop'), service('db-2', 'ledger')];
    install();
  });

  test('with two databases the switcher shows the name and the id', async () => {
    show();
    expect(await screen.findByText('ledger (db-2)')).toBeTruthy();
  });

  test('with one database, or the flag off, it shows the id as before', async () => {
    services = [service('db-2', 'ledger')];
    show();
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/projects'));
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/provision'));
    expect(await screen.findByText('db-2')).toBeTruthy();
    expect(screen.queryByText('ledger (db-2)')).toBeNull();
  });

  test('the flag off shows the id as before', async () => {
    multi = false;
    show();
    expect(await screen.findByText('db-2')).toBeTruthy();
  });
});
